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

package install

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/localuser"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

// labelPrefix starts every job's label; the edge's name ends it.
const labelPrefix = "com.railgrid.agent."

// launchdJob is where one job and its credential go, and as whom it runs.
type launchdJob struct {
	label, plistPath, credentialPath, logDir, home string
	// daemon: a LaunchDaemon of root's, run as user/group.
	daemon      bool
	user, group string
	uid, gid    int
}

func (j launchdJob) domain(uid int) string {
	if j.daemon {
		return "system"
	}
	return "gui/" + strconv.Itoa(uid)
}

func plistDir(root bool, home string) string {
	if root {
		return "/Library/LaunchDaemons"
	}
	return filepath.Join(home, "Library/LaunchAgents")
}

func resolveJob(root bool, home, edge, workerUser, plistPath string) (launchdJob, error) {
	if edge == "" || edge == "." || edge == ".." || strings.ContainsAny(edge, "/\\\x00") {
		return launchdJob{}, fmt.Errorf("edge name %q cannot name a launchd job", edge)
	}
	j := launchdJob{label: labelPrefix + edge, home: home, daemon: root}
	if root {
		if workerUser == "" {
			return launchdJob{}, fmt.Errorf("--worker-user is required as root: a LaunchDaemon runs the agent as that account, never as root (or install without sudo, as yourself)")
		}
		account, err := localuser.Resolve(workerUser, "", "")
		if err != nil {
			return launchdJob{}, err
		}
		j.home, j.user, j.group, j.uid, j.gid = account.Home, account.Username, account.Group, account.UID, account.GID
	} else if workerUser != "" {
		return launchdJob{}, fmt.Errorf("--worker-user is for a LaunchDaemon, installed with sudo; without it the agent runs as you")
	}
	j.plistPath = plistPath
	if j.plistPath == "" {
		j.plistPath = filepath.Join(plistDir(root, home), j.label+".plist")
	}
	j.credentialPath = filepath.Join(j.home, ".railgrid", j.label+".credential")
	j.logDir = filepath.Join(j.home, "Library/Logs/Railgrid")
	return j, nil
}

// launchdPlist renders the job. It holds no secret: the credential is read
// from the worker's own file.
func launchdPlist(o Options, j launchdJob) string {
	args := append([]string{o.Binary, "--credential-file", j.credentialPath}, o.Args...)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by railgrid-agent install. Remove with railgrid-agent uninstall. -->
<plist version="1.0">
<dict>
`)
	key := func(k, v string) { fmt.Fprintf(&b, "  <key>%s</key>\n  <string>%s</string>\n", k, xmlText(v)) }
	key("Label", j.label)
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, a := range args {
		fmt.Fprintf(&b, "    <string>%s</string>\n", xmlText(a))
	}
	b.WriteString("  </array>\n  <key>RunAtLoad</key>\n  <true/>\n  <key>KeepAlive</key>\n  <true/>\n  <key>ThrottleInterval</key>\n  <integer>10</integer>\n")
	if j.daemon {
		key("UserName", j.user)
		key("GroupName", j.group)
	}
	key("WorkingDirectory", j.home)
	b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	fmt.Fprintf(&b, "    <key>HOME</key>\n    <string>%s</string>\n", xmlText(j.home))
	// launchd starts jobs with a bare PATH; the harnesses live in these.
	b.WriteString("    <key>PATH</key>\n    <string>" + xmlText(filepath.Join(j.home, ".local/bin")) + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n  </dict>\n")
	key("ProcessType", "Background")
	key("StandardOutPath", filepath.Join(j.logDir, "agent-"+o.Edge.Name+".log"))
	key("StandardErrorPath", filepath.Join(j.logDir, "agent-"+o.Edge.Name+".log"))
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func xmlText(v string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(v))
	return b.String()
}

func installLaunchd(o Options) error {
	j, err := resolveJob(o.Root, o.Home, o.Edge.Name, o.WorkerUser, o.PlistPath)
	if err != nil {
		return err
	}
	plist := launchdPlist(o, j)
	domain := j.domain(o.UID)
	if o.DryRun {
		say(o.Out, "Would write %s (mode 0600, the credential)\nWould write %s:\n%s", j.credentialPath, j.plistPath, plist)
		say(o.Out, "Would run:\n  launchctl bootout %s/%s\n  launchctl bootstrap %s %s\n", domain, j.label, domain, j.plistPath)
		return nil
	}
	uid, gid := 0, 0
	if j.daemon {
		uid, gid = j.uid, j.gid
		if err := safeio.EnsureDir(j.logDir, 0o700, uid, gid); err != nil {
			return fmt.Errorf("preparing the log directory: %w", err)
		}
	} else if err := os.MkdirAll(j.logDir, 0o700); err != nil {
		return fmt.Errorf("preparing the log directory: %w", err)
	}
	if err := writeSecret(j.credentialPath, o.Credential, uid, gid); err != nil {
		return fmt.Errorf("writing the credential: %w", err)
	}
	if err := writeShared(j.plistPath, plist); err != nil {
		return fmt.Errorf("writing the job: %w", err)
	}
	// A job of that label already loaded is replaced; none is no error.
	_ = o.Run("launchctl", "bootout", domain+"/"+j.label)
	if err := o.Run("launchctl", "bootstrap", domain, j.plistPath); err != nil {
		return err
	}
	who := "you, while you are logged in"
	if j.daemon {
		who = j.user + ", from boot"
	}
	say(o.Out, "The agent of %s runs as %s (%s).\n  Status: launchctl print %s/%s\n  Logs:   %s\n",
		o.Edge.Name, who, j.plistPath, domain, j.label, filepath.Join(j.logDir, "agent-"+o.Edge.Name+".log"))
	return nil
}

func uninstallLaunchd(o UninstallOptions) error {
	edge := o.Edge
	if edge == "" && o.PlistPath == "" {
		found, err := filepath.Glob(filepath.Join(plistDir(o.Root, o.Home), labelPrefix+"*.plist"))
		if err != nil {
			return err
		}
		switch len(found) {
		case 0:
			return fmt.Errorf("no agent is installed in %s (sudo for a LaunchDaemon)", plistDir(o.Root, o.Home))
		case 1:
			edge = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(found[0]), labelPrefix), ".plist")
		default:
			return fmt.Errorf("%d agents are installed in %s: name one with --edge", len(found), plistDir(o.Root, o.Home))
		}
	}
	if edge == "" {
		edge = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(o.PlistPath), labelPrefix), ".plist")
	}
	j := launchdJob{label: labelPrefix + edge, plistPath: o.PlistPath, daemon: o.Root}
	if j.plistPath == "" {
		j.plistPath = filepath.Join(plistDir(o.Root, o.Home), j.label+".plist")
	}
	if _, err := os.Stat(j.plistPath); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is not installed", j.plistPath)
	} else if err != nil {
		return err
	}
	// The credential sits in the home of whoever the job ran as.
	home := o.Home
	if raw, err := os.ReadFile(j.plistPath); err == nil {
		if h := plistString(string(raw), "WorkingDirectory"); h != "" {
			home = h
		}
	}
	credentialPath := filepath.Join(home, ".railgrid", j.label+".credential")
	domain := j.domain(o.UID)
	if o.DryRun {
		say(o.Out, "Would run: launchctl bootout %s/%s\nWould remove %s and %s\n", domain, j.label, j.plistPath, credentialPath)
		return nil
	}
	if err := o.Run("launchctl", "bootout", domain+"/"+j.label); err != nil {
		say(o.Out, "Warning: %v\n", err)
	}
	for _, path := range []string{j.plistPath, credentialPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	say(o.Out, "Removed %s.\n", j.label)
	return nil
}

// plistString is the string value of key in a plist this package wrote.
func plistString(plist, key string) string {
	_, rest, ok := strings.Cut(plist, "<key>"+key+"</key>")
	if !ok {
		return ""
	}
	_, rest, ok = strings.Cut(rest, "<string>")
	if !ok {
		return ""
	}
	value, _, _ := strings.Cut(rest, "</string>")
	var out strings.Builder
	d := xml.NewDecoder(strings.NewReader("<v>" + value + "</v>"))
	for {
		t, err := d.Token()
		if err != nil {
			break
		}
		if c, ok := t.(xml.CharData); ok {
			out.Write(c)
		}
	}
	return out.String()
}
