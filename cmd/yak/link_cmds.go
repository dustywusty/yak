package main

import (
	"fmt"
	"io"

	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/spf13/cobra"
)

func printBoardLink(w io.Writer, l yak.BoardLink) {
	fmt.Fprintf(w, "%s  %s  %s  %s (revision %d)\n  %s  %s\n", l.ID, l.State, l.Relation, l.Title, l.Revision, l.ThreadID, l.URL)
	if l.Recipient != "" {
		fmt.Fprintf(w, "  Recipient: %s\n", l.Recipient)
	}
	if l.Delivery != "" {
		fmt.Fprintf(w, "  Delivery: %s\n  Answer: %s\n", l.Delivery, l.Draft)
	}
	if l.LastReply != "" {
		fmt.Fprintf(w, "  Last reply: %s\n", l.LastReply)
	}
}

func linkCmd() *cobra.Command {
	root := &cobra.Command{Use: "link", Short: "Attach external references and track who is waiting for replies"}
	output := func(cmd *cobra.Command, l *yak.BoardLink, err error) error {
		if err != nil {
			return err
		}
		if gf.json {
			return printJSON(l)
		}
		printBoardLink(cmd.OutOrStdout(), *l)
		return nil
	}
	var relation, recipient string
	add := boardCmd("add ITEM URL", "Attach a permalink to a thread or task", cobra.ExactArgs(2), func(cmd *cobra.Command, args []string, c *yak.Client, b string) error {
		if err := c.RequireCapability(cmd.Context(), yak.LinksCapability); err != nil {
			return err
		}
		l, err := c.AddLink(cmd.Context(), b, yak.NewLink{Item: args[0], URL: args[1], Relation: relation, Recipient: recipient}, idemKey(cmd))
		return output(cmd, l, err)
	})
	add.Flags().StringVar(&relation, "relation", "reference", "Relation, for example conversation, issue, or evidence")
	add.Flags().StringVar(&recipient, "waiting-for", "", "Track a reply owed to this person or group")
	addIdem(add)
	var filter yak.LinkFilter
	list := boardCmd("list", "List board links and their last replies", cobra.NoArgs, func(cmd *cobra.Command, args []string, c *yak.Client, b string) error {
		if err := c.RequireCapability(cmd.Context(), yak.LinksCapability); err != nil {
			return err
		}
		out := yak.LinkPage{Links: []yak.BoardLink{}}
		err := readKnowledgePages(cmd, func(opts yak.KnowledgePageOptions) (*string, error) {
			filter.Limit, filter.PageToken = opts.Limit, opts.PageToken
			page, err := c.ListLinks(cmd.Context(), b, filter)
			if err != nil {
				return nil, err
			}
			out.Links = append(out.Links, page.Links...)
			out.NextPageToken = page.NextPageToken
			return page.NextPageToken, nil
		})
		if err != nil {
			return err
		}
		if gf.json {
			return printJSON(out)
		}
		for _, l := range out.Links {
			printBoardLink(cmd.OutOrStdout(), l)
		}
		printKnowledgeContinuation(cmd.OutOrStdout(), out.NextPageToken)
		return nil
	})
	list.Flags().StringVar(&filter.Delivery, "delivery", "", "draft, queued, sending or sent")
	list.Flags().StringVar(&filter.State, "state", "", "waiting, replied, or reference")
	list.Flags().StringVar(&filter.Item, "item", "", "Thread or task ID")
	list.Flags().StringVar(&filter.Recipient, "recipient", "", "Exact person or group awaiting a reply")
	list.Flags().StringVar(&filter.Relation, "relation", "", "Relation to the work")
	list.Flags().StringVar(&filter.URL, "url", "", "Find work by its external destination")
	addKnowledgePaging(list)
	var update yak.LinkUpdate
	edit := boardCmd("update LINK_ID", "Record a sent reply, keep waiting, or reopen a follow-up", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, c *yak.Client, b string) error {
		if err := c.RequireCapability(cmd.Context(), yak.LinksCapability); err != nil {
			return err
		}
		l, err := c.UpdateLink(cmd.Context(), b, args[0], update, idemKey(cmd))
		return output(cmd, l, err)
	})
	edit.Flags().StringVar(&update.State, "state", "", "waiting or replied")
	edit.Flags().StringVar(&update.Reply, "reply", "", "Summary of what was actually sent")
	edit.Flags().Int64Var(&update.Revision, "revision", 0, "Link revision shown by list")
	_ = edit.MarkFlagRequired("revision")
	_ = edit.MarkFlagRequired("state")
	addIdem(edit)
	var action yak.ReplyAction
	reply := boardCmd("reply LINK_ID ACTION", "Draft, queue, verify, take, release or confirm a direct answer", cobra.ExactArgs(2), func(cmd *cobra.Command, args []string, c *yak.Client, b string) error {
		if err := c.RequireCapability(cmd.Context(), yak.LinksCapability); err != nil {
			return err
		}
		action.Action = args[1]
		l, err := c.ActOnReply(cmd.Context(), b, args[0], action, idemKey(cmd))
		return output(cmd, l, err)
	})
	reply.Flags().Int64Var(&action.Revision, "revision", 0, "Current link revision")
	reply.Flags().StringVar(&action.Text, "text", "", "Exact answer text")
	reply.Flags().StringVar(&action.EvidenceURL, "evidence", "", "Permalink supporting the answer")
	reply.Flags().StringVar(&action.ReceiptURL, "receipt", "", "Permalink to the message actually sent")
	reply.Flags().BoolVar(&action.DirectAsk, "direct-ask", false, "Confirm the source is a direct ask to the coordinator or its owner")
	_ = reply.MarkFlagRequired("revision")
	addIdem(reply)
	root.AddCommand(add, list, edit, reply)
	return root
}
