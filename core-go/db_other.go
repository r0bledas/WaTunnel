//go:build !ios

package watunnelcore

import _ "github.com/glebarez/go-sqlite"

const sqliteDriver = "sqlite"
const sqliteDSNParams = "?_pragma=foreign_keys(1)"
