package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/dustywusty/yak/sdk/go/yak"
)

// A task's successive claims have increasing epochs. Retain just the ID and
// epoch after settlement so a delayed acquisition response cannot restore it.
type cachedClaim struct {
	ID    string `json:"claim_id"`
	Epoch int64  `json:"epoch"`
	Proof string `json:"proof,omitempty"`
}

type claimCache string

func taskClaimCache(c *yak.Client, board, task string) claimCache {
	if c.Token == "" {
		return ""
	}
	scope, _ := json.Marshal([5]string{c.BaseURL, c.Token, gf.agent, board, task})
	return claimCache(fmt.Sprintf("%x.json", sha256.Sum256(scope)))
}

func (cache claimCache) directory(create bool) (string, error) {
	if cache == "" {
		return "", errors.New("no credential selected for the claim cache")
	}
	if custom := yakEnv("YAK_CONFIG"); custom != "" && gf.agent == "" {
		path, err := filepath.Abs(custom)
		if err != nil {
			return "", err
		}
		return protectedDir(create, filepath.Dir(path), path+".claims")
	}
	return privateConfigDir("claims", create)
}

func readClaimFile(path string) (cachedClaim, error) {
	var entry cachedClaim
	raw, err := privateRead(path)
	if err == nil {
		err = json.Unmarshal(raw, &entry)
	}
	return entry, err
}

func (cache claimCache) read() (cachedClaim, error) {
	dir, err := cache.directory(false)
	if err != nil {
		return cachedClaim{}, err
	}
	return readClaimFile(filepath.Join(dir, string(cache)))
}

// Serialize the read/compare/replace across CLI processes. Readers see either
// complete version. No network operation runs while this lock is held.
func (cache claimCache) update(create bool, change func(cachedClaim) cachedClaim) error {
	dir, err := cache.directory(create)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}

	path := filepath.Join(dir, string(cache))
	prev, err := readClaimFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := change(prev)
	if next == prev {
		return nil
	}
	return publishPrivate(path, true, func(w io.Writer) error { return json.NewEncoder(w).Encode(next) })
}

func (cache claimCache) remember(cl *yak.Claim, proof string) (bool, error) {
	saved := false
	err := cache.update(true, func(prev cachedClaim) cachedClaim {
		if prev.ID != "" && cl.Epoch <= prev.Epoch {
			saved = cl.ID == prev.ID && proof == prev.Proof
			return prev
		}
		saved = true
		return cachedClaim{ID: cl.ID, Epoch: cl.Epoch, Proof: proof}
	})
	return saved && err == nil, err
}

func (cache claimCache) forget(proof, claimID string) {
	if proof == "" {
		return
	}
	// Cleanup is best-effort after the server has answered. A stale proof
	// will be rejected by the server even if storage is unavailable.
	_ = cache.update(false, func(entry cachedClaim) cachedClaim {
		if entry.Proof == proof && (claimID == "" || claimID == entry.ID) {
			entry.Proof = ""
		}
		return entry
	})
}

func (cache claimCache) settled(proof string, task *yak.Task, err error) error {
	if err == nil || yak.IsClaimLost(err) {
		cache.forget(proof, "")
	}
	if err != nil {
		return err
	}
	return printTask(task)
}
