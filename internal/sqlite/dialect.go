package sqlite

import (
	"regexp"
	"strings"
)

// The schema and bound time.Time values use this fixed-width UTC encoding.
const nowSQL = "(strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')"

func effectiveState(at string) string {
	return "(CASE WHEN tk.state = 'claimed' AND tk.claim_expires_at <= " + at +
		" THEN 'ready' ELSE tk.state END)"
}

// These are the PostgreSQL expressions used by the shared record queries.
// Keep the substitutions specific: || can also concatenate text, and '{}' is
// an empty object in the label query but an empty array in the mention query.
var recordExpressions = strings.NewReplacer(
	"abby_task_effective_state(tk.state, tk.claim_expires_at, statement_timestamp())", effectiveState(nowSQL),
	"abby_task_effective_state(tk.state, tk.claim_expires_at, $5)", effectiveState("$5"),
	"jsonb_object_agg(key, value)", "json_group_object(key, value)",
	"'{}'::jsonb", "'{}'",
	"COALESCE((SELECT array_agg(actor_id ORDER BY actor_id) FROM message_mentions WHERE message_id=m.id), '{}')",
	"(SELECT json_group_array(actor_id ORDER BY actor_id) FROM message_mentions WHERE message_id=m.id)",
	"jsonb_set(payload, '{message}', $3::jsonb)", "json_set(payload, '$.message', json($3))",
	"bool_and(p.state = 'completed')", "min(p.state = 'completed')",
	"cardinality($4::text[])", "json_array_length($4)",
	"= ANY($2::text[])", "IN (SELECT value FROM json_each($2))",
	"= ANY($2)", "IN (SELECT value FROM json_each($2))",
	"= ANY($4)", "IN (SELECT value FROM json_each($4))",
	"$2::text[] IS NULL", "$2 IS NULL",
	"$5::text IS NOT NULL", "$5 IS NOT NULL",
	"now() - interval '1 hour'", "(strftime('%Y-%m-%dT%H:%M:%f', 'now', '-1 hour') || '000000Z')",
	"now()", nowSQL,
)

// SQLite treats $2 as a *named* parameter. Preserve the ordinal, including
// for repeated or out-of-order parameters, and leave quoted literals intact.
var parameterOrQuote = regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"|\$[1-9][0-9]*`)

// sqliteSQL translates the application's static SQL. All request data travels
// separately as bound values, including the elements of array parameters.
func sqliteSQL(query string) string {
	switch query {
	case "LOCK TABLE actors IN EXCLUSIVE MODE":
		// Bootstrap already holds the database write lock (BEGIN IMMEDIATE).
		return "SELECT 1"
	case "SELECT pg_advisory_xact_lock($1)":
		// A writer owns the lock before it reads the receipt, even for a new key.
		return "SELECT ?1"
	case "SELECT pg_notify('yak_events', $1)", "SELECT pg_notify('yak_events',$1)":
		// The local server wakes its in-process waiters after commit.
		return "SELECT ?1"
	}

	// Every locking read in the application runs in a write transaction.
	for _, suffix := range [...]string{" FOR UPDATE", " FOR UPDATE OF m", " FOR UPDATE OF tk", " FOR NO KEY UPDATE"} {
		if strings.HasSuffix(query, suffix) {
			query = strings.TrimSuffix(query, suffix)
			break
		}
	}
	return parameterOrQuote.ReplaceAllStringFunc(recordExpressions.Replace(query), func(token string) string {
		if token[0] == '$' {
			return "?" + token[1:]
		}
		return token
	})
}
