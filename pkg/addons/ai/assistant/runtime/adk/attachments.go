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

package adk

// A user message's attachments (runtime.Message.Attachments) travel through
// the turn as their ids, on the message's Extra, so the conversation eino
// keeps and checkpoints holds pointers only. Right before a model is asked,
// hydratingModel reads them through runtime.Input.Hydrate onto a copy of
// the request: the text the add-on made of them after the message's own, and
// the images as image parts. What was read is kept for the rest of the run,
// so a tool round does not read it again.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

// attachmentsKey is the member of a user message's Extra that names its
// attachments: their ids as a JSON array, in a string, which every
// checkpoint encoding keeps as it is.
const attachmentsKey = "railgrid.attachments"

// withAttachments marks m as carrying ids.
func withAttachments(m *schema.Message, ids []string) *schema.Message {
	if len(ids) == 0 {
		return m
	}
	raw, _ := json.Marshal(ids)
	if m.Extra == nil {
		m.Extra = map[string]any{}
	}
	m.Extra[attachmentsKey] = string(raw)
	return m
}

// attachmentsOf is the ids m carries.
func attachmentsOf(m *schema.Message) []string {
	if m == nil || m.Role != schema.User {
		return nil
	}
	raw, _ := m.Extra[attachmentsKey].(string)
	if raw == "" {
		return nil
	}
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return nil
	}
	return ids
}

// hydratingModel asks its model with every marked user message's
// attachments read in.
type hydratingModel struct {
	einomodel.BaseChatModel
	hydrate func(ctx context.Context, attachments []string) (runtime.Hydrated, error)

	mu   sync.Mutex
	read map[string]runtime.Hydrated
}

func (m *hydratingModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	hydrated, err := m.messages(ctx, input)
	if err != nil {
		return nil, err
	}
	return m.BaseChatModel.Generate(ctx, hydrated, opts...)
}

func (m *hydratingModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	hydrated, err := m.messages(ctx, input)
	if err != nil {
		return nil, err
	}
	return m.BaseChatModel.Stream(ctx, hydrated, opts...)
}

// messages is input with the attachments read in, onto copies: input itself
// is the conversation the turn keeps.
func (m *hydratingModel) messages(ctx context.Context, input []*schema.Message) ([]*schema.Message, error) {
	var out []*schema.Message
	for i, msg := range input {
		ids := attachmentsOf(msg)
		if len(ids) == 0 {
			continue
		}
		h, err := m.hydrated(ctx, ids)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = append([]*schema.Message(nil), input...)
		}
		c := *msg
		text := strings.TrimSpace(msg.Content + "\n" + h.Text)
		if len(h.Images) == 0 {
			c.Content = text
			out[i] = &c
			continue
		}
		// A message with images is all parts: a wire refuses text both as
		// the content and beside the parts.
		c.Content = ""
		parts := make([]schema.MessageInputPart, 0, len(h.Images)+1)
		if text != "" {
			parts = append(parts, schema.MessageInputPart{Type: schema.ChatMessagePartTypeText, Text: text})
		}
		for _, image := range h.Images {
			data := base64.StdEncoding.EncodeToString(image.Data)
			parts = append(parts, schema.MessageInputPart{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{
				MessagePartCommon: schema.MessagePartCommon{Base64Data: &data, MIMEType: image.MediaType},
			}})
		}
		c.UserInputMultiContent = parts
		out[i] = &c
	}
	if out == nil {
		return input, nil
	}
	return out, nil
}

func (m *hydratingModel) hydrated(ctx context.Context, ids []string) (runtime.Hydrated, error) {
	key := strings.Join(ids, "\x00")
	m.mu.Lock()
	h, ok := m.read[key]
	m.mu.Unlock()
	if ok {
		return h, nil
	}
	h, err := m.hydrate(ctx, ids)
	if err != nil {
		return runtime.Hydrated{}, fmt.Errorf("reading the attachments of a message: %w", err)
	}
	m.mu.Lock()
	if m.read == nil {
		m.read = map[string]runtime.Hydrated{}
	}
	m.read[key] = h
	m.mu.Unlock()
	return h, nil
}
