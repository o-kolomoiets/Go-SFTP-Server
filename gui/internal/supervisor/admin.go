// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Folder is a shared folder: a mount of the configuration.
type Folder struct {
	Name     string
	Path     string
	ReadOnly bool
}

// Settings are what the GUI writes with init --force. The configuration
// is their only record: the GUI reads them back with Read.
type Settings struct {
	Folders        []Folder
	Listen         []string // [":2022"] when empty
	OnConflict     string   // "rename" when empty
	PasswordLogins bool
}

// Shown is config show --json: the part of the configuration the GUI
// reads.
type Shown struct {
	File    string   `json:"file"`
	Include []string `json:"include"`
	Server  struct {
		Listen              []string `json:"listen"`
		HostKeys            []string `json:"host_keys"`
		HostKeyAutoGenerate bool     `json:"host_key_auto_generate"`
	} `json:"server"`
	Auth struct {
		Methods []string `json:"methods"`
	} `json:"auth"`
	Defaults struct {
		OnConflict string `json:"on_conflict"`
	} `json:"defaults"`
	Mounts map[string]ShownMount `json:"mounts"`
	Audit  struct {
		Output string `json:"output"`
	} `json:"audit"`
	Reload struct {
		DisconnectRemovedUsers bool `json:"disconnect_removed_users"`
	} `json:"reload"`
	// SetInFile are the names of the keys config.toml itself sets.
	SetInFile []string `json:"set_in_file"`
}

// ShownMount is a mount of config show --json.
type ShownMount struct {
	Path       string `json:"path"`
	ReadOnly   bool   `json:"read_only"`
	Create     bool   `json:"create"`
	OnConflict string `json:"on_conflict"`
}

// Person is an entry of user list --json.
type Person struct {
	Name           string            `json:"name"`
	Access         map[string]string `json:"access"`
	Keys           int               `json:"keys"`
	KeysUnreadable bool              `json:"keys_unreadable"`
	KeysOff        bool              `json:"keys_off"`
	Principals     []string          `json:"principals"`
	PrincipalsOff  bool              `json:"principals_off"`
	Password       bool              `json:"password"`
	PasswordOff    bool              `json:"password_off"`
	Expires        *string           `json:"expires"`
	Status         string            `json:"status"`
}

// Admin changes the GUI's configuration, only through gosftpd commands
// (ADR 0013, "Lifecycle"). Its methods return the warnings gosftpd wrote,
// for the GUI to show.
type Admin struct {
	G Gosftpd
	// ByHand are the settings made by hand (Read) that the person was
	// told of. A change that would write the configuration again without
	// others fails with a *ByHandError, before it changes anything.
	ByHand []string
}

// ByHandError is a change that was not made: it writes config.toml again,
// and would have dropped settings which were made by hand after the GUI
// read the file.
type ByHandError struct{ Keys []string }

func (e *ByHandError) Error() string {
	return "config.toml was changed by hand meanwhile (" + strings.Join(e.Keys, ", ") +
		"), and this change writes the file again without that. Nothing was changed: try again to go on"
}

func (a Admin) config() string { return a.G.Layout.Config() }

// Write writes the configuration of s with init --force, as the GUI writes
// it: no user of init's own, folders that must exist, the people's
// connections closed when they are disabled or removed, and the audit log
// in the state directory. init refuses an invalid configuration and then
// leaves the old file as it was.
func (a Admin) Write(ctx context.Context, s Settings) (warnings string, err error) {
	if len(s.Folders) == 0 {
		return "", errors.New("share at least one folder")
	}
	if err := a.G.Layout.Ensure(); err != nil {
		return "", err
	}
	l := a.G.Layout
	args := []string{
		"init", "--force", "--out", l.Config(), "--state-dir", l.Dir,
		"--no-user", "--no-create", "--disconnect-removed-users", "--audit-output", l.AuditLog(),
	}
	onConflict := s.OnConflict
	if onConflict == "" {
		onConflict = "rename"
	}
	args = append(args, "--on-conflict", onConflict)
	listen := s.Listen
	if len(listen) == 0 {
		listen = []string{":2022"}
	}
	for _, addr := range listen {
		args = append(args, "--listen", addr)
	}
	if s.PasswordLogins {
		args = append(args, "--password-logins")
	}
	for _, f := range s.Folders {
		args = append(args, "--dir", f.Name+"="+f.Path)
	}
	for _, f := range s.Folders {
		if f.ReadOnly {
			args = append(args, "--read-only", f.Name)
		}
	}
	_, warnings, err = a.G.run(ctx, nil, args...)
	return warnings, err
}

// Show is config show --json.
func (a Admin) Show(ctx context.Context) (Shown, error) {
	var s Shown
	err := a.G.runJSON(ctx, &s, "config", "show", "--json", "--config", a.config())
	return s, err
}

// Read returns the settings of the configuration, and the names of the
// keys that were set by hand: the next Write drops or resets them, which
// the GUI asks about first.
func (a Admin) Read(ctx context.Context) (s Settings, byHand []string, err error) {
	shown, err := a.Show(ctx)
	if err != nil {
		return Settings{}, nil, err
	}
	s.Listen = shown.Server.Listen
	s.OnConflict = shown.Defaults.OnConflict
	s.PasswordLogins = slices.Contains(shown.Auth.Methods, "password")
	for _, name := range slices.Sorted(maps.Keys(shown.Mounts)) {
		m := shown.Mounts[name]
		s.Folders = append(s.Folders, Folder{Name: name, Path: m.Path, ReadOnly: m.ReadOnly})
	}
	return s, setByHand(shown, a.G.Layout), nil
}

// setByHand returns the keys of the configuration that Write would drop or
// give another value: what a hand edit set. Write keeps the value of
// server.listen, defaults.on_conflict, and the path and read_only of a
// mount, which are the Settings.
func setByHand(s Shown, l Layout) []string {
	fixed := map[string]bool{ // whether the key has the value Write gives it
		"include":                         slices.Equal(s.Include, []string{"users.d/*.toml"}),
		"server.host_keys":                slices.Equal(s.Server.HostKeys, []string{l.HostKey()}),
		"server.host_key_auto_generate":   s.Server.HostKeyAutoGenerate,
		"auth.methods":                    slices.Equal(s.Auth.Methods, []string{"publickey"}) || slices.Equal(s.Auth.Methods, []string{"publickey", "password"}),
		"audit.output":                    s.Audit.Output == l.AuditLog(),
		"reload.disconnect_removed_users": s.Reload.DisconnectRemovedUsers,
	}
	var keys []string
	for k, same := range fixed {
		if !same {
			keys = append(keys, k)
		}
	}
	kept := []string{"config_version", "server.listen", "defaults.on_conflict"}
	for _, k := range s.SetInFile {
		if _, ok := fixed[k]; ok || slices.Contains(kept, k) {
			continue
		}
		// The last part of a mount's key is never quoted.
		if strings.HasPrefix(k, "mounts.") && slices.Contains([]string{"path", "read_only", "create", "on_conflict"}, k[strings.LastIndexByte(k, '.')+1:]) {
			continue // create and on_conflict: below, by their values
		}
		keys = append(keys, k)
	}
	for name, m := range s.Mounts {
		if m.OnConflict != s.Defaults.OnConflict {
			keys = append(keys, mountKey(name, "on_conflict"))
		}
		if m.Create {
			keys = append(keys, mountKey(name, "create"))
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// bareKey matches a name that TOML takes as a key without quotes.
var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// mountKey is the name of a mount's key.
func mountKey(mount, key string) string {
	if !bareKey.MatchString(mount) {
		mount = strconv.Quote(mount)
	}
	return "mounts." + mount + "." + key
}

// mayDrop refuses to drop settings made by hand that the person was not
// told of.
func (a Admin) mayDrop(byHand []string) error {
	untold := slices.DeleteFunc(slices.Clone(byHand), func(k string) bool { return slices.Contains(a.ByHand, k) })
	if len(untold) > 0 {
		return &ByHandError{Keys: untold}
	}
	return nil
}

// People is user list --json.
func (a Admin) People(ctx context.Context) ([]Person, error) {
	var ps []Person
	err := a.G.runJSON(ctx, &ps, "user", "list", "--json", "--config", a.config())
	return ps, err
}

// maxPasswordLen is the longest password gosftpd takes (auth.MaxPasswordLen).
const maxPasswordLen = 1024

// CheckPassword refuses a password that user add --password-stdin cannot
// take: it reads one line, so a password may hold no line break or other
// control character.
func CheckPassword(p string) error {
	if p == "" {
		return errors.New("the password is empty")
	}
	if len(p) > maxPasswordLen {
		return fmt.Errorf("the password is longer than %d bytes", maxPasswordLen)
	}
	if strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("the password holds a line break or another control character")
	}
	return nil
}

// keyTypes begin the types of OpenSSH public keys.
var keyTypes = []string{"ssh-", "ecdsa-", "sk-"}

// CheckKey refuses what cannot be an authorized_keys line before gosftpd
// gets it as an argument, which every user of this computer can read: a
// private key above all.
func CheckKey(key string) error {
	switch {
	case key == "":
		return errors.New("the public key is empty")
	case strings.Contains(key, "PRIVATE KEY") || strings.Contains(key, "PuTTY-User-Key-File") ||
		strings.Contains(key, "b3BlbnNzaC1rZXktdj"): // "openssh-key-v" in base64
		return errors.New("that is a private key, which nobody but its owner may have: ask for the public one, " +
			"the line of the file whose name ends in .pub")
	case strings.Contains(key, "BEGIN SSH2 PUBLIC KEY"):
		return errors.New("that is a public key in another format: ask for the one-line form, " +
			"which PuTTYgen shows as the key for pasting into OpenSSH, or ssh-keygen -i -f FILE prints")
	case strings.ContainsFunc(key, unicode.IsControl):
		return errors.New("the public key holds a line break: paste one key, which is one line")
	}
	if !slices.ContainsFunc(strings.Fields(key), func(f string) bool {
		return slices.ContainsFunc(keyTypes, func(t string) bool { return strings.HasPrefix(f, t) })
	}) {
		return errors.New("that is not a public key: paste the whole line, which begins with its type, such as ssh-ed25519")
	}
	return nil
}

// GeneratePassword returns 16 URL-safe characters from crypto/rand: 96
// bits.
func GeneratePassword() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// errNoAccess is a person added with no folder: user add needs one.
var errNoAccess = errors.New("give the person at least one folder")

// accessArgs are --access flags for access, folder name to permissions,
// in a stable order; --no-access for none.
func accessArgs(access map[string]string) []string {
	if len(access) == 0 {
		return []string{"--no-access"}
	}
	args := make([]string, 0, 2*len(access))
	for _, name := range slices.Sorted(maps.Keys(access)) {
		args = append(args, "--access", name+"="+access[name])
	}
	return args
}

// passwordLogins turns password logins on or off in the configuration,
// keeping the rest of its settings, if they are not so already: turned
// tells.
func (a Admin) passwordLogins(ctx context.Context, on bool) (turned bool, warnings string, err error) {
	s, byHand, err := a.Read(ctx)
	if err != nil {
		return false, "", err
	}
	if s.PasswordLogins == on {
		return false, "", nil
	}
	if err := a.mayDrop(byHand); err != nil {
		return false, "", err
	}
	s.PasswordLogins = on
	warnings, err = a.Write(ctx, s)
	return err == nil, warnings, err
}

// anyPassword reports whether a person has a password, enabled or not:
// password logins stay on while one does, so that enabling a person again
// never leaves them unable to log in.
func anyPassword(ps []Person) bool {
	return slices.ContainsFunc(ps, func(p Person) bool { return p.Password })
}

// AddWithPassword adds a person who logs in with password, turning
// password logins on first if nobody has a password yet. The password
// goes to gosftpd on stdin, never as an argument.
func (a Admin) AddWithPassword(ctx context.Context, name, password string, access map[string]string) (warnings string, err error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	if len(access) == 0 {
		return "", errNoAccess
	}
	turned, w1, err := a.passwordLogins(ctx, true)
	if err != nil {
		return w1, err
	}
	args := append([]string{"user", "add", name, "--password-stdin", "--write", "--config", a.config()}, accessArgs(access)...)
	_, w2, err := a.G.run(ctx, strings.NewReader(password+"\n"), args...)
	if err != nil && turned {
		// Password logins only while someone has a password: not after
		// an add that gosftpd refused.
		_, _, _ = a.passwordLogins(ctx, false)
	}
	return w1 + w2, err
}

// AddWithKey adds a person who logs in with key, an authorized_keys line.
func (a Admin) AddWithKey(ctx context.Context, name, key string, access map[string]string) (warnings string, err error) {
	key = strings.TrimSpace(key)
	if err := CheckKey(key); err != nil {
		return "", err
	}
	if len(access) == 0 {
		return "", errNoAccess
	}
	args := append([]string{"user", "add", name, "--key", key, "--write", "--config", a.config()}, accessArgs(access)...)
	_, warnings, err = a.G.run(ctx, nil, args...)
	return warnings, err
}

// SetAccess replaces what the person may do: folder name to permissions,
// none when access is empty. People who are connected keep the access
// they had until they disconnect (ADR 0005).
func (a Admin) SetAccess(ctx context.Context, name string, access map[string]string) (warnings string, err error) {
	args := append([]string{"user", "set", name, "--config", a.config()}, accessArgs(access)...)
	_, warnings, err = a.G.run(ctx, nil, args...)
	return warnings, err
}

// SetPassword gives the person a new password, turning password logins on
// first if nobody had a password.
func (a Admin) SetPassword(ctx context.Context, name, password string) (warnings string, err error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	turned, w1, err := a.passwordLogins(ctx, true)
	if err != nil {
		return w1, err
	}
	_, w2, err := a.G.run(ctx, strings.NewReader(password+"\n"), "user", "set", name, "--password-stdin", "--config", a.config())
	if err != nil && turned {
		// Password logins only while someone has a password: not after
		// a change that gosftpd refused.
		_, _, _ = a.passwordLogins(ctx, false)
	}
	return w1 + w2, err
}

// Disable keeps the person, but refuses their logins and ends their
// connections at the next reload. Password logins stay as they are.
func (a Admin) Disable(ctx context.Context, name string) (string, error) {
	_, w, err := a.G.run(ctx, nil, "user", "disable", name, "--config", a.config())
	return w, err
}

// Enable lets a disabled person log in again.
func (a Admin) Enable(ctx context.Context, name string) (string, error) {
	_, w, err := a.G.run(ctx, nil, "user", "enable", name, "--config", a.config())
	return w, err
}

// Remove removes the person, and turns password logins off when nobody
// with a password is left. They stay on, for nobody, with a warning, when
// that fails, or would drop settings made by hand.
func (a Admin) Remove(ctx context.Context, name string) (warnings string, err error) {
	_, w1, err := a.G.run(ctx, nil, "user", "remove", name, "--config", a.config())
	if err != nil {
		return w1, err
	}
	a.ByHand = nil // removing someone does not ask about them
	w2 := ""
	ps, err := a.People(ctx)
	if err == nil && !anyPassword(ps) {
		_, w2, err = a.passwordLogins(ctx, false)
	}
	if err != nil {
		why := err.Error()
		if _, ok := errors.AsType[*ByHandError](err); ok {
			why = "turning them off would drop settings made by hand in config.toml"
		}
		w2 += "Password logins stay on, though nobody has a password now: " + why + "\n"
	}
	return w1 + w2, nil
}

// SetFolders replaces the shared folders, keeping the other settings, as
// Change does.
func (a Admin) SetFolders(ctx context.Context, folders []Folder) (warnings string, err error) {
	return a.Change(ctx, func(s *Settings) { s.Folders = folders })
}

// Change reads the settings, applies edit and writes them if they
// changed. First it takes every folder that goes away from everyone who
// has it, since a grant for a missing folder makes the configuration
// invalid. It refuses to remove the last folder: a configuration needs
// one.
func (a Admin) Change(ctx context.Context, edit func(*Settings)) (warnings string, err error) {
	s, byHand, err := a.Read(ctx)
	if err != nil {
		return "", err
	}
	old := s
	old.Folders = slices.Clone(s.Folders)
	old.Listen = slices.Clone(s.Listen)
	edit(&s)
	if len(s.Folders) == 0 {
		return "", errors.New("keep at least one folder: a configuration needs one")
	}
	if settingsEqual(old, s) {
		return "", nil
	}
	if err := a.mayDrop(byHand); err != nil {
		return "", err
	}
	keep := map[string]bool{}
	for _, f := range s.Folders {
		keep[f.Name] = true
		// Write would refuse it too, once people lost their folders.
		if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("the folder %s does not exist: %s", f.Name, f.Path)
		}
	}
	ps, err := a.People(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range ps {
		access := maps.Clone(p.Access)
		maps.DeleteFunc(access, func(name, _ string) bool { return !keep[name] })
		if len(access) == len(p.Access) {
			continue
		}
		w, err := a.SetAccess(ctx, p.Name, access)
		b.WriteString(w)
		if err != nil {
			return b.String(), fmt.Errorf("taking the removed folders from %s: %w", p.Name, err)
		}
	}
	w, err := a.Write(ctx, s)
	b.WriteString(w)
	return b.String(), err
}

// settingsEqual reports whether a and b write the same configuration.
// The order of the folders does not matter: Read returns them by name.
func settingsEqual(a, b Settings) bool {
	norm := func(s Settings) Settings {
		if len(s.Listen) == 0 {
			s.Listen = []string{":2022"}
		}
		if s.OnConflict == "" {
			s.OnConflict = "rename"
		}
		s.Folders = slices.SortedFunc(slices.Values(s.Folders), func(x, y Folder) int { return strings.Compare(x.Name, y.Name) })
		return s
	}
	a, b = norm(a), norm(b)
	return slices.Equal(a.Folders, b.Folders) && slices.Equal(a.Listen, b.Listen) &&
		a.OnConflict == b.OnConflict && a.PasswordLogins == b.PasswordLogins
}
