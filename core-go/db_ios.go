//go:build ios

package watunnelcore

import _ "github.com/mattn/go-sqlite3"

const sqliteDriver = "sqlite3"
const sqliteDSNParams = "?_foreign_keys=on"
