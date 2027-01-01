package sdk

import "embed"

// Files bundles all zero-dependency drop-in SDKs and the v1 wire protocol spec
// so `norestart sdk <lang>` works from a single standalone binary.
//
//go:embed PROTOCOL.md js/* python/* go/* rust/* c/* lua/* shell/*
var Files embed.FS
