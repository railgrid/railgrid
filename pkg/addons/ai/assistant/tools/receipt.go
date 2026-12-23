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

package tools

import (
	"context"
	"sync"

	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// UIReceipt is an interactive HTML widget or mock emitted by render_ui.
// Stored on the settled tool item for UI rendering without inflating LLM
// tool-result text or replaying raw HTML in subsequent turns.
type UIReceipt struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Placement string `json:"placement"` // "inline" | "workbench"
	Summary   string `json:"summary,omitempty"`
	HTML      string `json:"html"`
}

// ImageReceipt is a persisted image (such as a browser screenshot) produced
// by a tool call and stored in the conversation's attachment store so the
// chat UI can render it inline and in the image gallery.
type ImageReceipt struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	SizeBytes   int64  `json:"sizeBytes"`
	SHA256      string `json:"sha256"`
}

// Receipt is what a call yields besides the text the model is shown: what
// the transcript keeps about the call for the person reading it. The engine
// records it on the call's tool item. It is provenance, never authority:
// whoever shows something derived from it checks the reader's access.
type Receipt struct {
	// Sources are the exact workspace objects the call read
	// (mcpsources), which a reply may cite.
	Sources []mcpsources.Reference `json:"sources,omitempty"`
	// App is the MCP App the call's tool names, when it has one
	// (mcpapp.go): never its HTML.
	App *AppReceipt `json:"app,omitempty"`
	// UI is an interactive HTML widget or mock emitted by render_ui.
	UI *UIReceipt `json:"ui,omitempty"`
	// Images are persisted tool-generated images (e.g. screenshots) linked to
	// the conversation's attachment store.
	Images []ImageReceipt `json:"images,omitempty"`
}

func (r Receipt) empty() bool {
	return len(r.Sources) == 0 && r.App == nil && r.UI == nil && len(r.Images) == 0
}

// Receipts collects the receipts of one turn's calls, by call id.
type Receipts struct {
	mu     sync.Mutex
	byCall map[string]Receipt
}

// NewReceipts is an empty collection.
func NewReceipts() *Receipts { return &Receipts{byCall: map[string]Receipt{}} }

type receiptsKey struct{}

// WithReceipts gives the calls run under ctx a place to record receipts.
func WithReceipts(ctx context.Context, r *Receipts) context.Context {
	return context.WithValue(ctx, receiptsKey{}, r)
}

// Record keeps receipt for the call on ctx (WithCall). Without a collection
// or a call it does nothing: a receipt is never needed to run a call.
func Record(ctx context.Context, receipt Receipt) {
	r, _ := ctx.Value(receiptsKey{}).(*Receipts)
	call, ok := CallFrom(ctx)
	if r == nil || !ok || call.ID == "" || receipt.empty() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byCall[call.ID] = receipt
}

// Take returns and forgets the receipt of a call.
func (r *Receipts) Take(callID string) (Receipt, bool) {
	if r == nil {
		return Receipt{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	receipt, ok := r.byCall[callID]
	delete(r.byCall, callID)
	return receipt, ok
}
