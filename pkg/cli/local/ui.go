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

package local

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// ui is what railgrid local shows while it works: numbered steps, each with
// the time it took, and on a terminal a spinner while one runs.
type ui struct {
	out io.Writer
	// tty says out is a terminal that can redraw a line.
	tty bool
	// in is where answers are read from; interactive says it is a
	// terminal, so a question can be asked.
	in          io.Reader
	interactive bool
	// steps is how many steps the command has, n the number of the one
	// running.
	steps, n int

	mu sync.Mutex
	// line is the spinner's line while a step runs on a terminal.
	line string
	// timings are the steps that ran, for --timings.
	timings []timing
}

type timing struct {
	name string
	took time.Duration
}

func newUI(out io.Writer) *ui {
	return &ui{out: out, tty: isTerminal(out), in: os.Stdin, interactive: isTerminal(os.Stdin)}
}

// isTerminal says whether w is a terminal that can redraw lines.
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" && enableEscapes(f)
}

// glyphs are the step marks: Windows' older consoles lack the symbols.
func glyphs() (spinner []string, done, failed string) {
	if runtime.GOOS == "windows" {
		return []string{"|", "/", "-", `\`}, "ok", "!!"
	}
	return []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}, "✓", "✗"
}

// printf writes a line that is not a step's.
func (u *ui) printf(format string, args ...any) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.clearLine()
	_, _ = fmt.Fprintf(u.out, format, args...)
	u.redraw()
}

// note writes a line under the step that runs: what it found or decided.
func (u *ui) note(format string, args ...any) {
	u.printf("        %s\n", fmt.Sprintf(format, args...))
}

// warn writes a warning: something up goes on with, that the person may
// want to change.
func (u *ui) warn(text string) {
	lines := strings.Split(text, "\n")
	u.printf("        ! %s\n", strings.Join(lines, "\n          "))
}

func (u *ui) clearLine() {
	if u.tty && u.line != "" {
		_, _ = io.WriteString(u.out, "\r\x1b[2K")
	}
}

func (u *ui) redraw() {
	if u.tty && u.line != "" {
		_, _ = io.WriteString(u.out, u.line)
	}
}

// step runs fn as the next numbered step, called title.
func (u *ui) step(title string, fn func() error) error {
	u.n++
	prefix := fmt.Sprintf("  [%d/%d]", u.n, u.steps)
	spinner, done, failed := glyphs()
	start := time.Now()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	if u.tty {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(120 * time.Millisecond)
			defer ticker.Stop()
			for i := 0; ; i++ {
				u.mu.Lock()
				u.clearLine()
				u.line = fmt.Sprintf("%s %s %s  %s", prefix, spinner[i%len(spinner)], title, clock(time.Since(start)))
				u.redraw()
				u.mu.Unlock()
				select {
				case <-stop:
					return
				case <-ticker.C:
				}
			}
		}()
	} else {
		_, _ = fmt.Fprintf(u.out, "%s %s\n", prefix, title)
	}

	err := fn()
	took := time.Since(start)
	close(stop)
	wg.Wait()
	u.timings = append(u.timings, timing{name: title, took: took})

	u.mu.Lock()
	defer u.mu.Unlock()
	u.clearLine()
	u.line = ""
	mark := done
	if err != nil {
		mark = failed
	}
	if u.tty {
		_, _ = fmt.Fprintf(u.out, "%s %s %s  %s\n", prefix, mark, title, short(took))
	} else if err == nil {
		_, _ = fmt.Fprintf(u.out, "%s done in %s\n", prefix, short(took))
	}
	return err
}

// confirm asks question and says whether the answer is yes; def is the
// answer to an empty line. Without a terminal to ask on, it is def.
func (u *ui) confirm(question string, def bool) bool {
	if !u.interactive {
		return def
	}
	choices := "[y/N]"
	if def {
		choices = "[Y/n]"
	}
	u.printf("  ? %s %s ", question, choices)
	answer, err := bufio.NewReader(u.in).ReadString('\n')
	if err != nil {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "":
		return def
	case "y", "yes":
		return true
	}
	return false
}

func (u *ui) writeTimings() {
	_, _ = fmt.Fprintln(u.out, "\nTimings:")
	for _, t := range u.timings {
		_, _ = fmt.Fprintf(u.out, "  %-50s %s\n", t.name, short(t.took))
	}
}

// clock is d as minutes and seconds, the spinner's.
func clock(d time.Duration) string {
	d = d.Round(time.Second)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// openBrowser opens url in the default browser, and says whether it could.
func openBrowser(ctx context.Context, goos, url string) bool {
	name, args := browserCommand(goos, isWSL(), url)
	if name == "" {
		return false
	}
	if _, err := exec.LookPath(name); err != nil {
		return false
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()
	return true
}

// browserCommand is the command that opens url on goos.
func browserCommand(goos string, wsl bool, url string) (string, []string) {
	switch {
	case goos == "darwin":
		return "open", []string{url}
	case goos == "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	case wsl:
		return "wslview", []string{url}
	case goos == "linux", goos == "freebsd":
		return "xdg-open", []string{url}
	}
	return "", nil
}

// isWSL says whether this is Linux in Windows' WSL, where the browser is
// Windows'.
func isWSL() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && strings.Contains(strings.ToLower(string(data)), "microsoft")
}
