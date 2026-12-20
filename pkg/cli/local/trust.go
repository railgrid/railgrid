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
	"context"
	"crypto/sha1" //nolint:gosec // the keychain names a certificate by its SHA-1
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Trusting the local CA: adding it to the trust stores of this computer, so
// that browsers and the railgrid command line accept the local railgrid's
// certificate. What a store is, and how it is changed, depends on the
// system: the keychain on macOS, the system's certificate bundle and the
// NSS databases of Chrome and Firefox on Linux, the user's root store on
// Windows (and on Windows too from WSL, where the browser is Windows').

// trustFileName is the CA's name in the system stores of Linux.
const trustFileName = "railgrid-local"

// trustEnv is what planTrust needs to know of the computer.
type trustEnv struct {
	goos string
	wsl  bool
	home string
	// root says the command runs as root: no sudo.
	root     bool
	lookPath func(string) (string, error)
	exists   func(string) bool
	glob     func(string) ([]string, error)
	// winCA is the CA file's Windows path, in WSL.
	winCA string
}

func currentTrustEnv(ctx context.Context, caFile string) trustEnv {
	home, _ := os.UserHomeDir()
	env := trustEnv{
		goos:     runtime.GOOS,
		wsl:      isWSL(),
		home:     home,
		root:     runtime.GOOS != "windows" && os.Geteuid() == 0,
		lookPath: exec.LookPath,
		exists:   func(p string) bool { _, err := os.Stat(p); return err == nil },
		glob:     filepath.Glob,
	}
	if env.wsl {
		if out, err := exec.CommandContext(ctx, "wslpath", "-w", caFile).Output(); err == nil {
			env.winCA = strings.TrimSpace(string(out))
		}
	}
	return env
}

// trustPlan is what trusting or untrusting takes: commands, run in order on
// the terminal (sudo and the keychain may ask for a password), and notes on
// what they cannot do.
type trustPlan struct {
	commands []command
	notes    []string
}

// ca is the CA certificate as the stores name it.
type caIdentity struct {
	file   string
	sha1   string
	serial string
}

func identify(caFile string) (caIdentity, error) {
	cert, err := readCertificate(caFile)
	if err != nil {
		return caIdentity{}, err
	}
	if cert == nil {
		return caIdentity{}, fmt.Errorf("there is no local CA at %s", caFile)
	}
	sum := sha1.Sum(cert.Raw) //nolint:gosec // the keychain's name for it
	return caIdentity{file: caFile, sha1: strings.ToUpper(hex.EncodeToString(sum[:])), serial: cert.SerialNumber.Text(16)}, nil
}

// planTrust is how to add the CA to the stores (add) or remove it.
func planTrust(env trustEnv, ca caIdentity, add bool) trustPlan {
	var p trustPlan
	sudo := func(name string, args ...string) command {
		if env.root {
			return command{name: name, args: args}
		}
		return command{name: "sudo", args: append([]string{name}, args...)}
	}
	switch env.goos {
	case "darwin":
		keychain := filepath.Join(env.home, "Library", "Keychains", "login.keychain-db")
		if add {
			p.commands = append(p.commands, command{name: "security", args: []string{"add-trusted-cert", "-r", "trustRoot", "-k", keychain, ca.file}})
		} else {
			p.commands = append(p.commands,
				command{name: "security", args: []string{"remove-trusted-cert", ca.file}},
				command{name: "security", args: []string{"delete-certificate", "-Z", ca.sha1, keychain}})
		}
	case "windows":
		if add {
			p.commands = append(p.commands, command{name: "certutil", args: []string{"-user", "-addstore", "Root", ca.file}})
		} else {
			p.commands = append(p.commands, command{name: "certutil", args: []string{"-user", "-delstore", "Root", ca.serial}})
		}
	case "linux":
		p.commands = append(p.commands, linuxSystemTrust(env, ca, add, sudo, &p.notes)...)
		p.commands = append(p.commands, nssTrust(env, ca, add, &p.notes)...)
		if env.wsl {
			switch {
			case env.winCA == "":
				p.notes = append(p.notes, "The browser runs on Windows: add "+ca.file+" to Windows' trusted root certificates too.")
			case add:
				p.commands = append(p.commands, command{name: "certutil.exe", args: []string{"-user", "-addstore", "Root", env.winCA}})
			default:
				p.commands = append(p.commands, command{name: "certutil.exe", args: []string{"-user", "-delstore", "Root", ca.serial}})
			}
		}
	default:
		p.notes = append(p.notes, "Add "+ca.file+" to this system's trusted root certificates.")
	}
	return p
}

// linuxSystemTrust adds the CA to the certificate bundle of the
// distribution's kind: Debian's, Fedora's or Arch's.
func linuxSystemTrust(env trustEnv, ca caIdentity, add bool, sudo func(string, ...string) command, notes *[]string) []command {
	has := func(tool string) bool { _, err := env.lookPath(tool); return err == nil }
	switch {
	case env.exists("/usr/local/share/ca-certificates") && has("update-ca-certificates"):
		target := "/usr/local/share/ca-certificates/" + trustFileName + ".crt"
		if add {
			return []command{sudo("cp", ca.file, target), sudo("update-ca-certificates")}
		}
		return []command{sudo("rm", "-f", target), sudo("update-ca-certificates", "--fresh")}
	case env.exists("/etc/pki/ca-trust/source/anchors") && has("update-ca-trust"):
		target := "/etc/pki/ca-trust/source/anchors/" + trustFileName + ".pem"
		if add {
			return []command{sudo("cp", ca.file, target), sudo("update-ca-trust", "extract")}
		}
		return []command{sudo("rm", "-f", target), sudo("update-ca-trust", "extract")}
	case has("trust"):
		if add {
			return []command{sudo("trust", "anchor", "--store", ca.file)}
		}
		return []command{sudo("trust", "anchor", "--remove", ca.file)}
	}
	*notes = append(*notes, "Add "+ca.file+" to this system's trusted certificates (the railgrid command line uses them).")
	return nil
}

// nssTrust adds the CA to the NSS databases Chrome and Firefox keep their
// own certificates in on Linux.
func nssTrust(env trustEnv, ca caIdentity, add bool, notes *[]string) []command {
	var dbs []string
	for _, dir := range []string{
		filepath.Join(env.home, ".pki", "nssdb"),
		filepath.Join(env.home, "snap", "chromium", "current", ".pki", "nssdb"),
	} {
		if env.exists(filepath.Join(dir, "cert9.db")) {
			dbs = append(dbs, dir)
		}
	}
	for _, pattern := range []string{
		filepath.Join(env.home, ".mozilla", "firefox", "*", "cert9.db"),
		filepath.Join(env.home, "snap", "firefox", "common", ".mozilla", "firefox", "*", "cert9.db"),
	} {
		matches, _ := env.glob(pattern)
		for _, m := range matches {
			dbs = append(dbs, filepath.Dir(m))
		}
	}
	if len(dbs) == 0 {
		return nil
	}
	if _, err := env.lookPath("certutil"); err != nil {
		if add {
			*notes = append(*notes, "Chrome and Firefox keep certificates of their own. Install certutil "+
				"(sudo apt install libnss3-tools, or sudo dnf install nss-tools) and run `railgrid local trust` again, "+
				"or import "+ca.file+" in their certificate settings.")
		}
		return nil
	}
	var out []command
	for _, db := range dbs {
		if add {
			out = append(out, command{name: "certutil", args: []string{"-A", "-d", "sql:" + db, "-t", "C,,", "-n", caCommonName, "-i", ca.file}})
		} else {
			out = append(out, command{name: "certutil", args: []string{"-D", "-d", "sql:" + db, "-n", caCommonName}})
		}
	}
	return out
}

// trust adds the local CA to this computer's trust stores.
func (e *environment) trust(ctx context.Context) error {
	if _, err := ensureCA(e.caDir); err != nil {
		return err
	}
	caFile := filepath.Join(e.caDir, caCertFile)
	ca, err := identify(caFile)
	if err != nil {
		return err
	}
	plan := planTrust(currentTrustEnv(ctx, caFile), ca, true)
	for _, c := range plan.commands {
		if err := e.runInteractive(ctx, c); err != nil {
			return fmt.Errorf("trusting the local certificate: %w", err)
		}
	}
	for _, note := range plan.notes {
		e.ui.warn(note)
	}
	return nil
}

// untrust removes the local CA from this computer's trust stores. A store
// that does not have it is no failure.
func (e *environment) untrust(ctx context.Context) {
	caFile := filepath.Join(e.caDir, caCertFile)
	ca, err := identify(caFile)
	if err != nil {
		return
	}
	plan := planTrust(currentTrustEnv(ctx, caFile), ca, false)
	for _, c := range plan.commands {
		_ = e.runInteractive(ctx, c)
	}
}
