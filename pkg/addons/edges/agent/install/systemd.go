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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

// systemdPaths are where a unit and its credential go: the system's for
// root, the user's otherwise.
func systemdPaths(root bool, home, unit string) (unitPath, credentialPath string) {
	if root {
		return filepath.Join("/etc/systemd/system", unit+".service"), filepath.Join("/etc/railgrid-agent", unit+".credential")
	}
	return filepath.Join(home, ".config/systemd/user", unit+".service"), filepath.Join(home, ".config/railgrid-agent", unit+".credential")
}

// systemdUnit renders the unit. A root agent keeps its state under
// /var/lib/railgrid-agent (StateDirectory) unless --state-dir says otherwise.
func systemdUnit(o Options, credentialPath string) string {
	args := []string{o.Binary, "--credential-file", credentialPath}
	if o.Root && !hasFlag(o.Args, "state-dir") {
		args = append(args, "--state-dir", "/var/lib/railgrid-agent")
	}
	args = append(args, o.Args...)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = systemdQuote(a)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by railgrid-agent install. Remove with railgrid-agent uninstall.\n")
	fmt.Fprintf(&b, "[Unit]\nDescription=Railgrid edge agent (%s)\nAfter=network-online.target\nWants=network-online.target\n\n", o.Edge.Name)
	fmt.Fprintf(&b, "[Service]\nType=simple\nExecStart=%s\nRestart=always\nRestartSec=10\n", strings.Join(quoted, " "))
	if o.Root {
		b.WriteString("Environment=HOME=/root\nStateDirectory=railgrid-agent\nStateDirectoryMode=0700\n")
		b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	} else {
		b.WriteString("\n[Install]\nWantedBy=default.target\n")
	}
	return b.String()
}

// systemdQuote quotes one ExecStart argument: systemd splits on whitespace,
// expands % specifiers and $ variables, and reads C-style escapes in quotes.
func systemdQuote(arg string) string {
	arg = strings.ReplaceAll(arg, "%", "%%")
	arg = strings.ReplaceAll(arg, "$", "$$")
	if arg != "" && !strings.ContainsAny(arg, " \t\n\"'\\;") {
		return arg
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(arg) + `"`
}

func systemctl(o Options) []string {
	if o.Root {
		return []string{"systemctl"}
	}
	return []string{"systemctl", "--user"}
}

func installSystemd(o Options) error {
	if o.UnitName == "" {
		o.UnitName = DefaultUnitName
	}
	if strings.ContainsAny(o.UnitName, "/\\ ") || o.UnitName == "." || o.UnitName == ".." {
		return fmt.Errorf("--unit-name %q is not a unit name", o.UnitName)
	}
	unitPath, credentialPath := systemdPaths(o.Root, o.Home, o.UnitName)
	unit := systemdUnit(o, credentialPath)
	ctl := systemctl(o)
	commands := [][]string{
		append(append([]string{}, ctl...), "daemon-reload"),
		append(append([]string{}, ctl...), "enable", o.UnitName+".service"),
		append(append([]string{}, ctl...), "restart", o.UnitName+".service"),
	}
	if o.DryRun {
		say(o.Out, "Would write %s (mode 0600, the credential)\nWould write %s:\n%s\nWould run:\n", credentialPath, unitPath, unit)
		for _, c := range commands {
			say(o.Out, "  %s\n", strings.Join(c, " "))
		}
		return nil
	}
	if err := writeSecret(credentialPath, o.Credential, 0, 0); err != nil {
		return fmt.Errorf("writing the credential: %w", err)
	}
	if err := writeShared(unitPath, unit); err != nil {
		return fmt.Errorf("writing the unit: %w (as root, or without sudo for a user unit)", err)
	}
	for _, c := range commands {
		if err := o.Run(c[0], c[1:]...); err != nil {
			return err
		}
	}
	logs := "journalctl -u " + o.UnitName + " -f"
	status := "systemctl status " + o.UnitName
	if !o.Root {
		logs = "journalctl --user -u " + o.UnitName + " -f"
		status = "systemctl --user status " + o.UnitName
	}
	say(o.Out, "The agent of %s runs as %s.\n  Status: %s\n  Logs:   %s\n", o.Edge.Name, unitPath, status, logs)
	if !o.Root {
		say(o.Out, "It runs while you are logged in. To start it at boot: loginctl enable-linger %s\n", os.Getenv("USER"))
	}
	return nil
}

func uninstallSystemd(o UninstallOptions) error {
	if o.UnitName == "" {
		o.UnitName = DefaultUnitName
	}
	unitPath, credentialPath := systemdPaths(o.Root, o.Home, o.UnitName)
	if _, err := os.Stat(unitPath); errors.Is(err, fs.ErrNotExist) {
		where := "a user unit"
		if o.Root {
			where = "a system unit"
		}
		return fmt.Errorf("%s is not installed as %s (--unit-name for another name; sudo for a system unit)", o.UnitName, where)
	} else if err != nil {
		return err
	}
	ctl := []string{"systemctl"}
	if !o.Root {
		ctl = append(ctl, "--user")
	}
	if o.DryRun {
		say(o.Out, "Would run: %s disable --now %s.service\nWould remove %s and %s\n", strings.Join(ctl, " "), o.UnitName, unitPath, credentialPath)
		return nil
	}
	if err := o.Run(ctl[0], append(ctl[1:], "disable", "--now", o.UnitName+".service")...); err != nil {
		say(o.Out, "Warning: %v\n", err)
	}
	for _, path := range []string{unitPath, credentialPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := o.Run(ctl[0], append(ctl[1:], "daemon-reload")...); err != nil {
		return err
	}
	say(o.Out, "Removed %s.\n", o.UnitName)
	return nil
}

// writeSecret writes the credential, readable by its owner alone, into a
// directory of the agent's own (0700). uid/gid 0 keep the writer's.
func writeSecret(path, credential string, uid, gid int) error {
	if err := safeio.EnsureDir(filepath.Dir(path), 0o700, uid, gid); err != nil {
		return err
	}
	return safeio.WriteFile(path, []byte(credential+"\n"), 0o600, uid, gid)
}

// writeShared writes a unit or a job, which holds no secret, into a
// directory that may be the system's: it is created when missing and its
// mode is left alone.
func writeShared(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return safeio.WriteFile(path, []byte(content), 0o644, 0, 0)
}
