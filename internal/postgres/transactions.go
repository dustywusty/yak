package postgres

import "github.com/dustywusty/yak/internal/sqlstore"

// The hosted and embedded servers use the same coordination queries. Each
// driver's pool implements the transaction semantics needed by those queries.
type Database = sqlstore.Database
type Tx = sqlstore.Tx
