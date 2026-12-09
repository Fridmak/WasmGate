// Package plugintemplate embeds the guest project copied by
// "wasmgate plugin new". The files are ordinary Rust sources and fixtures; the
// embed package exists so the CLI can create a project without a checkout.
package plugintemplate

import "embed"

// FS holds the template tree: Cargo.toml, Cargo.lock, README.md, .gitignore,
// src/lib.rs, .cargo/config.toml and fixtures/allow.json. The all: prefix
// includes hidden files. testdata/ is repository-only and is not copied.
//
//go:embed Cargo.toml Cargo.lock README.md src fixtures all:.cargo all:.gitignore
var FS embed.FS
