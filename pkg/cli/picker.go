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

package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// errCancelled is returned when the user leaves a picker without choosing.
var errCancelled = errors.New("nothing chosen")

// choice is one line of a picker.
type choice struct {
	// title is what the line is; indent sets it under the line above.
	title  string
	indent bool
	// detail says more about it, dimmed.
	detail string
	// current marks where things are now.
	current bool
}

// picker is a list to choose one line from: arrows to move, typing to
// filter, enter to choose. It holds what is shown, apart from the terminal
// it is shown on.
type picker struct {
	title   string
	choices []choice
	filter  string
	// shown are the choices the filter leaves, as indexes into choices;
	// cursor is an index into shown.
	shown  []int
	cursor int
}

// pickerRows is how many choices are visible at once.
const pickerRows = 12

func newPicker(title string, choices []choice) *picker {
	p := &picker{title: title, choices: choices}
	p.narrow()
	// Start where things are now.
	for i, index := range p.shown {
		if choices[index].current {
			p.cursor = i
			break
		}
	}
	return p
}

// narrow applies the filter.
func (p *picker) narrow() {
	p.shown = p.shown[:0]
	wanted := strings.ToLower(strings.TrimSpace(p.filter))
	for i, c := range p.choices {
		if wanted == "" || strings.Contains(strings.ToLower(c.title+" "+c.detail), wanted) {
			p.shown = append(p.shown, i)
		}
	}
	p.cursor = max(0, min(p.cursor, len(p.shown)-1))
}

// key is one thing the user did.
type key int

const (
	keyNone key = iota
	keyUp
	keyDown
	keyEnter
	keyCancel
	keyBackspace
	keyText
)

// readKey makes sense of what one read from a raw terminal returned.
func readKey(input []byte) (key, string) {
	switch s := string(input); {
	case s == "\x1b[A" || s == "\x1bOA" || s == "\x10":
		return keyUp, ""
	case s == "\x1b[B" || s == "\x1bOB" || s == "\x0e":
		return keyDown, ""
	case s == "\r" || s == "\n":
		return keyEnter, ""
	case s == "\x1b" || s == "\x03" || s == "\x04":
		return keyCancel, ""
	case s == "\x7f" || s == "\x08":
		return keyBackspace, ""
	case len(input) > 0 && input[0] != 0x1b && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 }):
		return keyText, s
	}
	return keyNone, ""
}

// press applies a key. It reports the index of the choice made, or -1, and
// whether the picker is done.
func (p *picker) press(k key, text string) (chosen int, done bool) {
	switch k {
	case keyUp:
		p.cursor = max(0, p.cursor-1)
	case keyDown:
		p.cursor = max(0, min(len(p.shown)-1, p.cursor+1))
	case keyBackspace:
		if p.filter != "" {
			runes := []rune(p.filter)
			p.filter = string(runes[:len(runes)-1])
			p.narrow()
		}
	case keyText:
		p.filter += text
		p.narrow()
	case keyCancel:
		return -1, true
	case keyEnter:
		if len(p.shown) > 0 {
			return p.shown[p.cursor], true
		}
	}
	return -1, false
}

const (
	styleBold  = "\x1b[1m"
	styleDim   = "\x1b[2m"
	styleReset = "\x1b[0m"
)

// lines is the picker as it is drawn.
func (p *picker) lines() []string {
	head := styleBold + p.title + styleReset
	if p.filter != "" {
		head += styleDim + "  filter: " + p.filter + styleReset
	}
	out := []string{head, ""}
	if len(p.shown) == 0 {
		out = append(out, styleDim+"  nothing matches"+styleReset)
	}
	// The details line up in a column of their own.
	label := func(c choice) string {
		if c.indent {
			return "  " + c.title
		}
		return c.title
	}
	width := 0
	for _, c := range p.choices {
		width = max(width, utf8.RuneCountInString(label(c)))
	}
	first := max(0, min(p.cursor-pickerRows+1, len(p.shown)-pickerRows))
	last := min(first+pickerRows, len(p.shown))
	for i := first; i < last; i++ {
		c := p.choices[p.shown[i]]
		title := label(c)
		title += strings.Repeat(" ", width-utf8.RuneCountInString(title))
		detail := c.detail
		if c.current {
			detail = strings.TrimPrefix(detail+" · current", " · ")
		}
		line := "  " + title
		if i == p.cursor {
			line = styleBold + "› " + title + styleReset
		}
		if detail != "" {
			line += styleDim + "  " + detail + styleReset
		}
		out = append(out, line)
	}
	if len(p.shown) > pickerRows {
		out = append(out, styleDim+fmt.Sprintf("  %d-%d of %d", first+1, last, len(p.shown))+styleReset)
	}
	return append(out, "", styleDim+"↑/↓ move · type to filter · enter choose · esc cancel"+styleReset)
}

// interactive reports whether a picker can be shown: someone is at a
// terminal on both ends.
func interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// pick shows a picker on the terminal and returns the index of the choice
// made. It draws on stderr, so stdout stays what the command prints.
func pick(title string, choices []choice) (int, error) {
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return -1, fmt.Errorf("taking over the terminal: %w", err)
	}
	defer term.Restore(fd, state) //nolint:errcheck

	p := newPicker(title, choices)
	screen := io.Writer(os.Stderr)
	_, _ = io.WriteString(screen, "\x1b[?25l")
	defer io.WriteString(screen, "\x1b[?25h") //nolint:errcheck
	drawn := 0
	draw := func(lines []string) {
		var b strings.Builder
		if drawn > 0 {
			// Back to the first line of what was drawn, and clear from there.
			fmt.Fprintf(&b, "\x1b[%dA", drawn)
		}
		b.WriteString("\r\x1b[J")
		for _, line := range lines {
			b.WriteString(line + "\r\n")
		}
		_, _ = io.WriteString(screen, b.String())
		drawn = len(lines)
	}
	buffer := make([]byte, 32)
	for {
		draw(p.lines())
		n, err := os.Stdin.Read(buffer)
		if err != nil {
			draw(nil)
			return -1, errCancelled
		}
		if chosen, done := p.press(readKey(buffer[:n])); done {
			// Leave nothing of the picker behind: what happened is said next.
			draw(nil)
			if chosen < 0 {
				return -1, errCancelled
			}
			return chosen, nil
		}
	}
}
