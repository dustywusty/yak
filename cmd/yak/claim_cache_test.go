package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/spf13/cobra"
)

func manualTaskCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	saved, stdout := gf, os.Stdout
	defer func() { gf, os.Stdout = saved, stdout }()
	output, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	os.Stdout = output
	root := &cobra.Command{Use: "yak", SilenceUsage: true, SilenceErrors: true}
	addGlobalFlags(root)
	root.AddCommand(taskCmd())
	root.SetArgs(append([]string{"task"}, args...))
	err = root.Execute()
	data, readErr := os.ReadFile(output.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), err
}

func manualClaimEnv(t *testing.T, endpoint string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "client.json"))
	t.Setenv("YAK_URL", endpoint)
	t.Setenv("YAK_BOARD", "b")
	t.Setenv("YAK_TOKEN", "operator-token")
	t.Setenv("YAK_AGENT", "")
	t.Setenv("YAK_TOKEN_FILE", "")
	t.Setenv("YAK_CLAIM_PROOF", "")
	t.Setenv("ABBY_CLAIM_PROOF", "")
}

func TestManualClaimAndSettle(t *testing.T) {
	for _, tc := range []struct {
		name          string
		claim, settle []string
	}{
		{"complete", []string{"claim", "task_1"}, []string{"complete", "task_1", "delivery confirmed"}},
		{"fail", []string{"claim", "task_1"}, []string{"fail", "task_1", "--reason", "dependency failed"}},
		{"release", []string{"next", "--json"}, []string{"release", "task_1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeServer(t, 90)
			manualClaimEnv(t, server.srv.URL)
			got, err := manualTaskCLI(t, tc.claim...)
			if err != nil {
				t.Fatal(err)
			}
			if tc.claim[0] == "next" {
				var result yak.ClaimResponse
				if json.Unmarshal([]byte(got), &result) != nil || result.ProofValue() != testProof {
					t.Fatal("JSON claim lost proof")
				}
			} else if got != testProof+"\n" {
				t.Fatal("redirected stdout lost raw proof")
			}
			if _, err := manualTaskCLI(t, "renew", "task_1"); err != nil {
				t.Fatal(err)
			}
			if _, err := manualTaskCLI(t, tc.settle...); err != nil {
				t.Fatal(err)
			}
			if tc.name == "complete" && server.requests("/complete")[0].Body["result"].(map[string]any)["summary"] != "delivery confirmed" {
				t.Fatal("missing positional result")
			}
			if _, err := manualTaskCLI(t, "release", "task_1"); !isUsageErr(err) {
				t.Fatalf("settled proof still available: %v", err)
			}
		})
	}
}

func TestManualClaimReplaysAndOverrides(t *testing.T) {
	const task = "/v1/boards/b/tasks/task_1"
	var claimCalls, attempts int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case task + "/claims":
			claimCalls++
			if r.Header.Get("Idempotency-Key") != "same-claim" {
				t.Error("missing claim key")
			}
			out := map[string]any{"outcome": "claimed", "claim": map[string]any{"id": "claim_1", "task_id": "task_1", "epoch": 1}}
			if claimCalls == 1 {
				out["proof"] = testProof
			} else {
				w.Header().Set("Idempotent-Replayed", "true")
				out["proof_unavailable"] = true
			}
			writeJSON(w, 201, out)
		case task + "/block":
			if r.Header.Get(yak.HeaderClaimProof) != testProof {
				t.Error("missing claimant block proof")
			}
			writeJSON(w, 200, taskView("blocked"))
		case task + "/complete":
			attempts++
			if r.Header.Get("Idempotency-Key") != "same-result" {
				t.Error("missing completion key")
			}
			if attempts <= 2 {
				want := []string{"file", "environment"}[attempts-1]
				if r.Header.Get(yak.HeaderClaimProof) != want {
					t.Errorf("wrong proof override on attempt %d", attempts)
				}
				problem(w, 409, "claim_lost")
				return
			}
			if r.Header.Get(yak.HeaderClaimProof) != testProof {
				t.Error("expected original cached proof")
			}
			problem(w, 400, "validation_failed")
		default:
			problem(w, 404, "not_found")
		}
	}))
	defer api.Close()
	manualClaimEnv(t, api.URL)
	args := []string{"claim", "task_1", "--json", "--idempotency-key", "same-claim"}
	if _, err := manualTaskCLI(t, args...); err != nil {
		t.Fatal(err)
	}
	got, err := manualTaskCLI(t, args...)
	if exitCode(err) != exitClaimLost || !strings.Contains(got, `"proof_unavailable":true`) || strings.Contains(got, testProof) || claimCalls != 2 {
		t.Fatalf("bad proofless replay: %v", err)
	}
	t.Setenv("YAK_CLAIM_PROOF", "environment")
	file := filepath.Join(t.TempDir(), "override")
	if err := os.WriteFile(file, []byte("file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	complete := []string{"complete", "task_1", "--summary", "summary", "--idempotency-key", "same-result"}
	if _, err := manualTaskCLI(t, append(complete, "--proof-file", file)...); !yak.IsClaimLost(err) {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, complete...); !yak.IsClaimLost(err) {
		t.Fatal(err)
	}
	t.Setenv("YAK_CLAIM_PROOF", "")
	if _, err := manualTaskCLI(t, complete...); !yak.IsCode(err, "validation_failed") {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, "block", "task_1", "--claimant", "--reason", "waiting"); err != nil {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, "complete", "task_1"); !isUsageErr(err) {
		t.Fatalf("blocked claim still cached: %v", err)
	}
}

func TestManualClaimCacheUnavailable(t *testing.T) {
	server := newFakeServer(t, 90)
	manualClaimEnv(t, server.srv.URL)
	bad := os.Getenv("YAK_CONFIG") + ".claims"
	if err := os.Symlink(t.TempDir(), bad); err != nil {
		t.Fatal(err)
	}
	got, err := manualTaskCLI(t, "claim", "task_1")
	if err != nil || got != testProof+"\n" {
		t.Fatalf("cache failure lost raw proof: %v", err)
	}
	if _, err := manualTaskCLI(t, "release", "task_1"); err == nil {
		t.Fatal("followed symlink to reach cache")
	}
	proofFile := filepath.Join(t.TempDir(), "explicit")
	target := filepath.Join(t.TempDir(), "untouched")
	if err := os.Symlink(target, proofFile+".tmp"); err != nil {
		t.Fatal(err)
	}
	got, err = manualTaskCLI(t, "claim", "task_1", "--proof-file", proofFile, "--json")
	if err != nil || strings.Contains(got, testProof) {
		t.Fatalf("explicit claim file failed: %v", err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("followed predictable staging symlink: %v", err)
	}
	if _, err := manualTaskCLI(t, "release", "task_1", "--proof-file", proofFile); err != nil {
		t.Fatal(err)
	}
}

func TestManualClaimIsolation(t *testing.T) {
	manualClaimEnv(t, "https://yak.example")
	t.Setenv("YAK_CONFIG", "")
	c := yak.New("https://yak.example", "first-credential")
	original := taskClaimCache(c, "board", "task")
	claim := &yak.Claim{ID: "clm", Epoch: 1}
	if ok, err := original.remember(claim, testProof); err != nil || !ok {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "yak", "claims")
	for path, mode := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, string(original)): 0600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s want mode %o: %v", path, mode, err)
		}
	}
	for _, cc := range []claimCache{
		taskClaimCache(c, "board", "another-task"),
		taskClaimCache(c, "another-board", "task"),
		taskClaimCache(yak.New(c.BaseURL, "second-credential"), "board", "task"),
		taskClaimCache(yak.New("https://second.example", c.Token), "board", "task"),
	} {
		if _, err := cc.read(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("claim escaped scope: %v", err)
		}
	}
	saved := gf
	defer func() { gf = saved }()
	gf.agent = "other-agent"
	if _, err := taskClaimCache(c, "board", "task").read(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim escaped agent: %v", err)
	}
}

func TestManualClaimFilePrivacy(t *testing.T) {
	manualClaimEnv(t, "https://yak.example")
	cache := taskClaimCache(yak.New("https://yak.example", "token"), "board", "task")
	dir, err := cache.directory(true)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, string(cache))
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte(`{"claim_id":"x","epoch":1,"proof":"elsewhere"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, file); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.read(); err == nil {
		t.Fatal("read a symlink")
	}
	if _, err := cache.remember(&yak.Claim{ID: "claim", Epoch: 2}, testProof); err == nil {
		t.Fatal("wrote through a symlink")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.read(); err == nil {
		t.Fatal("read a world-readable cache file")
	}
}

func TestManualClaimOldResponses(t *testing.T) {
	manualClaimEnv(t, "https://yak.example")
	cache := taskClaimCache(yak.New("https://yak.example", "token"), "board", "task")
	older := &yak.Claim{ID: "older", Epoch: 1}
	newer := &yak.Claim{ID: "newer", Epoch: 2}
	if ok, err := cache.remember(older, "old-proof"); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := cache.remember(newer, "new-proof"); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := cache.remember(older, "old-proof"); ok || err != nil {
		t.Fatalf("late claim replaced newer entry: %v", err)
	}
	cache.forget("old-proof", "")
	entry, err := cache.read()
	if err != nil || entry.Proof != "new-proof" {
		t.Fatalf("late settlement removed newer entry: %v", err)
	}
	cache.forget("new-proof", "")
	if ok, err := cache.remember(newer, "new-proof"); ok || err != nil {
		t.Fatalf("late replay revived settled proof: %v", err)
	}
	entry, err = cache.read()
	if err != nil || entry.Proof != "" {
		t.Fatalf("retained settled proof: %v", err)
	}
}

func TestManualClaimTransientSettlementRetry(t *testing.T) {
	f := newFakeServer(t, 90)
	f.settle = func(op string, n int) int {
		if n == 1 {
			return 503
		} // The server committed, but the response was lost.
		return 200
	}
	manualClaimEnv(t, f.srv.URL)
	if _, err := manualTaskCLI(t, "claim", "task_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, "complete", "task_1", "--summary", "ready", "--idempotency-key", "result-key"); err != nil {
		t.Fatal(err)
	}
	calls := f.requests("/complete")
	if len(calls) < 2 {
		t.Fatal("missing retry")
	}
	for _, call := range calls {
		if call.Key != "result-key" || call.Proof != testProof {
			t.Fatal("retry changed key or proof")
		}
	}
}

func TestManualClaimLost(t *testing.T) {
	f := newFakeServer(t, 90)
	f.renew = func(int) int { return 409 }
	manualClaimEnv(t, f.srv.URL)
	if _, err := manualTaskCLI(t, "claim", "task_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, "renew", "task_1", "--claim", "older-claim"); exitCode(err) != exitClaimLost {
		t.Fatalf("wrong exit for another claim: %v", err)
	}
	if _, err := manualTaskCLI(t, "renew", "task_1"); !yak.IsClaimLost(err) {
		t.Fatal(err)
	}
	if _, err := manualTaskCLI(t, "release", "task_1"); !isUsageErr(err) {
		t.Fatalf("claim_lost left an available proof: %v", err)
	}
}

func TestManualClaimRedirectPolicy(t *testing.T) {
	manualClaimEnv(t, "https://origin.example")
	c := yak.New("https://origin.example", "token")
	cache := taskClaimCache(c, "board", "task")
	if ok, err := cache.remember(&yak.Claim{ID: "claim", Epoch: 1}, testProof); !ok || err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	addProofFlag(cmd)
	if _, err := proofArg(cmd, c, cache); err != nil {
		t.Fatal(err)
	}
	next := &http.Request{URL: &url.URL{Scheme: "https", Host: "other.example"}}
	via := []*http.Request{{URL: &url.URL{Scheme: "https", Host: "origin.example"}}}
	if c.HTTP.CheckRedirect == nil || c.HTTP.CheckRedirect(next, via) == nil {
		t.Fatal("cached proof request permits redirect to another endpoint")
	}
}

func TestManualClaimNextNoWork(t *testing.T) {
	f := newFakeServer(t, 90)
	f.claimNext = func(int) string { return "no_work" }
	manualClaimEnv(t, f.srv.URL)
	got, err := manualTaskCLI(t, "next", "--json", "--idempotency-key", "no-work-key")
	var response yak.ClaimResponse
	if exitCode(err) != exitTimeout || json.Unmarshal([]byte(got), &response) != nil || response.Outcome != "no_work" || !response.TimedOut {
		t.Fatalf("no-work result: %q, %v", got, err)
	}
	if calls := f.requests("/claim-next"); len(calls) != 1 || calls[0].Key != "no-work-key" {
		t.Fatal("missing claim-next key")
	}
}

func TestManualClaimFileOptOut(t *testing.T) {
	f := newFakeServer(t, 90)
	manualClaimEnv(t, f.srv.URL)
	path := filepath.Join(t.TempDir(), "proof")
	got, err := manualTaskCLI(t, "claim", "task_1", "--proof-file", path)
	if err != nil || got != "" {
		t.Fatalf("explicit proof destination: %q, %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("explicit file is not private: %v", err)
	}
	if _, err := manualTaskCLI(t, "complete", "task_1"); !isUsageErr(err) {
		t.Fatalf("explicit destination also cached its proof: %v", err)
	}
	if _, err := manualTaskCLI(t, "complete", "task_1", "--proof-file", path, "summary", "--summary", "duplicate"); !isUsageErr(err) {
		t.Fatalf("ambiguous summary: %v", err)
	}
	if _, err := manualTaskCLI(t, "complete", "task_1", "--proof-file", path, "--summary", "traditional"); err != nil {
		t.Fatal(err)
	}
	if calls := f.requests("/complete"); len(calls) != 1 || calls[0].Body["result"].(map[string]any)["summary"] != "traditional" {
		t.Fatal("legacy --summary changed")
	}
}

func TestManualClaimConcurrentResponses(t *testing.T) {
	manualClaimEnv(t, "https://yak.example")
	cache := taskClaimCache(yak.New("https://yak.example", "token"), "board", "task")
	const latest = 24
	var wg sync.WaitGroup
	for epoch := int64(1); epoch <= latest; epoch++ {
		wg.Go(func() {
			cl := &yak.Claim{ID: fmt.Sprint(epoch), Epoch: epoch}
			proof := fmt.Sprintf("proof-%d", epoch)
			if _, err := cache.remember(cl, proof); err != nil {
				t.Error(err)
				return
			}
			if epoch < latest {
				cache.forget(proof, "")
			}
		})
	}
	wg.Wait()
	entry, err := cache.read()
	if err != nil || entry.Epoch != latest || entry.Proof != "proof-24" {
		t.Fatalf("newest claim lost after concurrent replies: %v", err)
	}
}
