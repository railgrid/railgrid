/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package builtinskills is the skills the platform ships: `ai init` seeds
// each one as a SharedSkill of the ai add-on's workspace, which every
// workspace that binds the add-on reads through kcp's cache, and the apps MCP
// guides (list_guides, read_guide) read them from here. No catalog reads this
// filesystem as a skill source. Each directory is one skill, its SKILL.md and
// the files it refers to; nothing here holds a credential, an endpoint or a
// host path.
package builtinskills

import "embed"

// FS is the bundled skill directories.
//
//go:embed build-addon build-app build-skill generative-ui grill-me humanize learn railgrid-auth railgrid-embed slide-design
var FS embed.FS
