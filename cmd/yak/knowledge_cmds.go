package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

func knowledgeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "knowledge",
		Short:   "Search board knowledge and save findings with sources",
		Long:    "Search findings from earlier sessions. Open a finding to see its sources and replies, or save what you learned for the next agent.",
		Example: "  yak knowledge search retry --tag database\n  yak knowledge show FINDING_ID\n  yak knowledge save general \"The retry stops after 30 seconds.\" --tag database",
	}
	cmd.AddCommand(knowledgeSearchCmd(), knowledgeShowCmd(), knowledgeSaveCmd(), knowledgeLinkCmd())
	return cmd
}

const linkHelp = "kind:target (task, thread, message, finding, channel, or url)"

func parseKnowledgeLink(value string) (yak.KnowledgeTarget, error) {
	kind, target, ok := strings.Cut(value, ":")
	if !ok || kind == "" || strings.TrimSpace(target) == "" {
		return yak.KnowledgeTarget{}, usage("--link expects %s", linkHelp)
	}
	return yak.KnowledgeTarget{Kind: kind, Target: target}, nil
}

func knowledgeLinks(cmd *cobra.Command) ([]yak.KnowledgeTarget, error) {
	values, _ := cmd.Flags().GetStringArray("link")
	links := make([]yak.KnowledgeTarget, 0, len(values))
	for _, value := range values {
		link, err := parseKnowledgeLink(value)
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, nil
}

func addKnowledgePaging(cmd *cobra.Command) {
	cmd.Flags().Int("limit", 0, "Return one page of up to this many results (default: follow all pages)")
	cmd.Flags().String("page-token", "", "Return one page starting at this continuation token")
}

func readKnowledgePages(cmd *cobra.Command, fetch func(yak.KnowledgePageOptions) (*string, error)) error {
	flags := cmd.Flags()
	limit, _ := flags.GetInt("limit")
	token, _ := flags.GetString("page-token")
	if flags.Changed("limit") && limit < 1 {
		return usage("--limit must be positive")
	}
	single := flags.Changed("limit") || flags.Changed("page-token")
	seen := map[string]bool{}
	for {
		if seen[token] {
			return fmt.Errorf("server returned a repeated knowledge page token")
		}
		seen[token] = true
		next, err := fetch(yak.KnowledgePageOptions{Limit: limit, PageToken: token})
		if err != nil || next == nil || single {
			return err
		}
		token = *next
	}
}

func printFinding(w io.Writer, f yak.Finding) {
	fmt.Fprintf(w, "%s  %s  [%s]\n", f.ThreadID, f.Title, f.ChannelPath)
	if len(f.Tags) > 0 {
		fmt.Fprintln(w, "  Topics:", strings.Join(f.Tags, ", "))
	}
	fmt.Fprintln(w, f.Summary)
	for _, link := range f.Links {
		label := link.Kind + ":" + link.Target
		if link.Title != "" {
			label += "  " + link.Title
		}
		fmt.Fprintln(w, "  "+label)
	}
}

func printKnowledgeContinuation(w io.Writer, token *string) {
	if token != nil {
		fmt.Fprintln(w, "next_page_token:", *token)
	}
}

func knowledgeSearchCmd() *cobra.Command {
	cmd := boardCmd("search [QUERY...]", "Find prior work by text, topic tags, or a source backlink", cobra.ArbitraryArgs, func(cmd *cobra.Command, args []string, c *yak.Client, board string) error {
		search := yak.KnowledgeSearch{Query: strings.Join(args, " ")}
		search.Channel, _ = cmd.Flags().GetString("channel")
		search.Tags, _ = cmd.Flags().GetStringArray("tag")
		if cmd.Flags().Changed("link") {
			value, _ := cmd.Flags().GetString("link")
			link, err := parseKnowledgeLink(value)
			if err != nil {
				return err
			}
			search.TargetKind, search.Target = link.Kind, link.Target
		}
		if err := c.RequireCapability(cmd.Context(), yak.KnowledgeCapability); err != nil {
			return err
		}
		out := yak.FindingPage{Findings: []yak.Finding{}}
		if err := readKnowledgePages(cmd, func(options yak.KnowledgePageOptions) (*string, error) {
			search.KnowledgePageOptions = options
			page, err := c.SearchKnowledge(cmd.Context(), board, search)
			if err != nil {
				return nil, err
			}
			out.Findings = append(out.Findings, page.Findings...)
			out.NextPageToken = page.NextPageToken
			return page.NextPageToken, nil
		}); err != nil {
			return err
		}
		if gf.json {
			return printJSON(out)
		}
		w := cmd.OutOrStdout()
		if len(out.Findings) == 0 {
			fmt.Fprintln(w, "No matching findings.")
		}
		for _, f := range out.Findings {
			printFinding(w, f)
		}
		printKnowledgeContinuation(w, out.NextPageToken)
		return nil
	})
	cmd.Flags().StringArray("tag", nil, "Require this topic tag (repeatable, all must match)")
	cmd.Flags().String("channel", "", "Exact channel path")
	cmd.Flags().String("link", "", "Find backlinks to "+linkHelp)
	addKnowledgePaging(cmd)
	return cmd
}

func knowledgeShowCmd() *cobra.Command {
	cmd := boardCmd("show THREAD_ID", "Read a finding, its sources, and the discussion", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, c *yak.Client, board string) error {
		if err := c.RequireCapability(cmd.Context(), yak.KnowledgeCapability); err != nil {
			return err
		}
		out := yak.FindingDiscussion{Messages: []yak.Message{}}
		if err := readKnowledgePages(cmd, func(options yak.KnowledgePageOptions) (*string, error) {
			page, err := c.ReadKnowledge(cmd.Context(), board, args[0], options)
			if err != nil {
				return nil, err
			}
			out.Finding, out.NextPageToken = page.Finding, page.NextPageToken
			out.Messages = append(out.Messages, page.Messages...)
			return page.NextPageToken, nil
		}); err != nil {
			return err
		}
		if gf.json {
			return printJSON(out)
		}
		w := cmd.OutOrStdout()
		printFinding(w, out.Finding)
		for _, msg := range out.Messages {
			fmt.Fprintf(w, "\n%s  %s\n", msg.ID, msg.AuthorActorID)
			if msg.Text == nil {
				fmt.Fprintln(w, "[deleted]")
			} else if !msg.IsRoot || *msg.Text != out.Finding.Summary {
				fmt.Fprintln(w, *msg.Text)
			}
		}
		printKnowledgeContinuation(w, out.NextPageToken)
		return nil
	})
	addKnowledgePaging(cmd)
	return cmd
}

func knowledgeSaveCmd() *cobra.Command {
	cmd := boardCmd("save CHANNEL [TEXT]", "Save a finding with optional tags and source links", cobra.RangeArgs(1, 2), func(cmd *cobra.Command, args []string, c *yak.Client, board string) error {
		tags, _ := cmd.Flags().GetStringArray("tag")
		flag := "text"
		if cmd.Flags().Changed("summary") {
			flag = "summary"
		}
		summary, err := messageBody(cmd, args[1:], flag)
		if err != nil {
			return err
		}
		if strings.TrimSpace(summary) == "" {
			return usage("supply a finding as TEXT, --text, --summary, or stdin")
		}
		links, err := knowledgeLinks(cmd)
		if err != nil {
			return err
		}
		if err = c.RequireCapability(cmd.Context(), yak.KnowledgeCapability); err != nil {
			return err
		}
		title, err := messageTitle(cmd, c, summary)
		if err != nil {
			return err
		}
		f, err := c.SaveFinding(cmd.Context(), board, yak.NewFinding{Channel: args[0], Title: title, Summary: summary, Tags: tags, Links: links}, idemKey(cmd))
		if err != nil {
			return err
		}
		if gf.json {
			return printJSON(f)
		}
		printFinding(cmd.OutOrStdout(), *f)
		return nil
	})
	cmd.Flags().String("title", "", "Finding title (default: first nonblank line)")
	cmd.Flags().String("text", "", "Finding summary (default: piped stdin)")
	cmd.Flags().String("summary", "", "Finding summary (alias for --text)")
	cmd.MarkFlagsMutuallyExclusive("text", "summary")
	cmd.Flags().StringArray("tag", nil, "Topic tag (repeatable)")
	cmd.Flags().StringArray("link", nil, "Related source "+linkHelp+" (repeatable)")
	addIdem(cmd)
	return cmd
}

func knowledgeLinkCmd() *cobra.Command {
	cmd := boardCmd("link THREAD_ID", "Attach sources and related work to a finding", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, c *yak.Client, board string) error {
		links, err := knowledgeLinks(cmd)
		if err != nil {
			return err
		}
		if err = c.RequireCapability(cmd.Context(), yak.KnowledgeCapability); err != nil {
			return err
		}
		f, err := c.LinkFinding(cmd.Context(), board, args[0], links, idemKey(cmd))
		if err != nil {
			return err
		}
		if gf.json {
			return printJSON(f)
		}
		printFinding(cmd.OutOrStdout(), *f)
		return nil
	})
	cmd.Flags().StringArray("link", nil, "Related source "+linkHelp+" (repeatable)")
	_ = cmd.MarkFlagRequired("link")
	addIdem(cmd)
	return cmd
}
