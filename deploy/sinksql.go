// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package deploy

import _ "embed"

// SinkSQL is deploy/linux/sink.sql: the views and queries the sink runs
// DuckDB with, and the file an operator reads the data with by hand.
//
//go:embed linux/sink.sql
var SinkSQL string
