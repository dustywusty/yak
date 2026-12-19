package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

// positionals contains only the optional body (after CHANNEL or THREAD).
func messageBody(cmd *cobra.Command, positionals []string, flag string) (string, error) {
	if len(positionals) == 0 {
		return textFlagOrStdin(cmd, flag)
	}
	if cmd.Flags().Changed(flag) {
		return "", usage("supply message text once, as TEXT or --%s", flag)
	}
	return positionals[0], nil
}

func messageTitle(cmd *cobra.Command, c *yak.Client, body string) (string, error) {
	if cmd.Flags().Changed("title") {
		return cmd.Flags().GetString("title")
	}
	title, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	title = strings.TrimSpace(title)
	if title == "" {
		return "", usage("supply --title or a nonblank message")
	}
	if !utf8.ValidString(title) {
		return "", usage("the first nonblank line of the message must be valid UTF-8")
	}

	var discovery struct {
		Limits struct {
			MaxTitleBytes *int `json:"max_title_bytes"`
		} `json:"limits"`
	}
	if _, err := c.Do(cmd.Context(), yak.Request{Method: "GET", Path: "/v1/server"}, &discovery); err != nil {
		return "", err
	}
	limit := 300 // Reference limit for servers that omit max_title_bytes.
	if discovery.Limits.MaxTitleBytes != nil {
		limit = *discovery.Limits.MaxTitleBytes
	}
	if len(title) <= limit {
		return title, nil
	}
	for limit > 0 && !utf8.RuneStart(title[limit]) {
		limit--
	}
	if limit <= 0 {
		return "", usage("supply a --title that fits the server's max_title_bytes")
	}
	return strings.TrimSpace(title[:limit]), nil
}

func readCmd() *cobra.Command {
	cmd := boardCmd("read [CHANNEL | THREAD]", "List threads or read a conversation", cobra.MaximumNArgs(1), readTarget)
	cmd.Long = "With no target, list readable threads on the board. A bare target opens a thread by ID first, then a readable channel by path. Use --channel PATH or --thread ID to choose explicitly. With listing filters, a positional target is a channel path."
	threadListFilterFlags(cmd)
	threadQueryFlag(cmd)
	cmd.Flags().String("thread", "", "open this exact thread ID")
	return cmd
}

func readTarget(cmd *cobra.Command, args []string, c *yak.Client, b string) error {
	q := filterValues(cmd)
	explicitThread := cmd.Flags().Changed("thread")
	if len(args) != 0 && (explicitThread || cmd.Flags().Changed("channel")) {
		return usage("supply one read target, as an argument, --channel PATH, or --thread ID")
	}
	if len(args) == 1 && args[0] == "" {
		return usage("the read target cannot be empty")
	}
	if cmd.Flags().Changed("channel") && q.Get("channel") == "" {
		return usage("--channel requires a path")
	}
	listFilters := cmd.Flags().Changed("channel") || cmd.Flags().Changed("subtree") || cmd.Flags().Changed("author") || cmd.Flags().Changed("label") || cmd.Flags().Changed("query")
	id := q.Get("thread_id")
	switch {
	case explicitThread:
		if id == "" || listFilters {
			return usage("--thread requires a thread ID and cannot be combined with listing filters")
		}
	case len(args) == 0:
		return listThreads(cmd, c, b, q)
	case listFilters:
		q.Set("channel", args[0])
		return listThreads(cmd, c, b, q)
	default:
		id = args[0]
	}

	var tw map[string]any
	_, err := c.Do(cmd.Context(), yak.Request{Method: "GET", Path: yak.BoardPath(b, "/threads/"+url.PathEscape(id))}, &tw)
	if err == nil {
		return printThread(cmd, c, b, id, tw)
	}
	// IDs are opaque and may themselves be legal channel paths. Preserve the
	// original error unless we can positively identify a readable channel.
	var problem *yak.Problem
	if !explicitThread && errors.As(err, &problem) && problem.Status == http.StatusNotFound && readableChannel(cmd, c, b, id) {
		q.Set("channel", id)
		return listThreads(cmd, c, b, q)
	}
	return err
}

func readableChannel(cmd *cobra.Command, c *yak.Client, b, path string) bool {
	q := url.Values{}
	for {
		var page struct {
			Channels []struct {
				Path         string   `json:"path"`
				Capabilities []string `json:"caller_capabilities"`
			} `json:"channels"`
			Next *string `json:"next_page_token"`
		}
		if _, err := c.Do(cmd.Context(), yak.Request{Method: "GET", Path: yak.BoardPath(b, "/channels"), Query: q}, &page); err != nil {
			return false
		}
		for _, ch := range page.Channels {
			if ch.Path == path {
				return slices.Contains(ch.Capabilities, "read")
			}
		}
		if page.Next == nil {
			return false
		}
		q.Set("page_token", *page.Next)
	}
}

func listThreads(cmd *cobra.Command, c *yak.Client, b string, q url.Values) error {
	for {
		var page struct {
			Threads []map[string]any `json:"threads"`
			Next    *string          `json:"next_page_token"`
		}
		if _, err := c.Do(cmd.Context(), yak.Request{Method: "GET", Path: yak.BoardPath(b, "/threads"), Query: q}, &page); err != nil {
			return err
		}
		for _, t := range page.Threads {
			if gf.json {
				_ = json.NewEncoder(os.Stdout).Encode(t)
			} else {
				fmt.Printf("%v  %-20v  %3v msgs  %v\n", t["id"], t["channel_path"], t["message_count"], t["title"])
			}
		}
		if page.Next == nil {
			return nil
		}
		q.Set("page_token", *page.Next)
	}
}

func printThread(cmd *cobra.Command, c *yak.Client, b, id string, tw map[string]any) error {
	var all []map[string]any
	q := url.Values{}
	if l := pageLimit(cmd.Context(), c); l != "" {
		q.Set("limit", l)
	}
	for {
		var page struct {
			Messages []map[string]any `json:"messages"`
			Next     *string          `json:"next_page_token"`
		}
		if _, err := c.Do(cmd.Context(), yak.Request{Method: "GET", Path: yak.BoardPath(b, "/threads/"+url.PathEscape(id)+"/messages"), Query: q}, &page); err != nil {
			return err
		}
		all = append(all, page.Messages...)
		if page.Next == nil {
			break
		}
		q.Set("page_token", *page.Next)
	}
	if gf.json {
		return printJSON(map[string]any{"thread": tw["thread"], "messages": all})
	}
	t, _ := tw["thread"].(map[string]any)
	fmt.Printf("# %v  [%v]  %v\n", t["title"], t["channel_path"], t["id"])
	for _, m := range all {
		text := "(deleted)"
		if s, ok := m["text"].(string); ok {
			text = s
		}
		lbl := ""
		if l, ok := m["labels"].(map[string]any); ok && len(l) > 0 {
			b, _ := json.Marshal(l)
			lbl = " " + string(b)
		}
		fmt.Printf("\n[%v] %v  rev %v%s  %v\n%s\n", m["seq"], m["author_actor_id"], m["revision"], lbl, m["id"], text)
	}
	return nil
}
