// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package assets gives the infrastructure add-on's Addon manifest to code outside the
// add-on's binary: the operator reads what the add-on requires from it. The
// binary embeds this whole directory itself (../assets.go). The add-on's
// module reads its kinds from KCP; a binary that uses only Addon links only
// the manifest's bytes.
package assets

import "embed"

// Addon is addon.yaml, the Addon the add-on ships and `init` applies.
//
//go:embed addon.yaml
var Addon []byte

// KCP is the APIExport (kcp/apiexport.yaml) and the schemas it names, for
// the add-on's module, which reads its kinds from the export wherever it is
// started.
//
//go:embed kcp
var KCP embed.FS
