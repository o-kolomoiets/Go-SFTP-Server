// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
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
	// Create is set when gosftpd makes the folder if it is missing: only
	// by hand, and Write does not keep it.
	Create bool
}

// UserPlaceholder as the last part of a folder's path stands for the
// person who connects: each has a directory of their own there.
const UserPlaceholder = "{user}"

// PerPerson reports whether the folder is one directory per person, which
// only a hand edit of the configuration makes.
func (f Folder) PerPerson() bool { return filepath.Base(f.Path) == UserPlaceholder }

// Dir is the directory that must be there for the folder to be shared:
// its path, or the directory that holds those of the people.
func (f Folder) Dir() string {
	if f.PerPerson() {
		return filepath.Dir(f.Path)
	}
	return f.Path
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
	// Seen is what the person saw when they decided on the change. A
	// change that replaces what was changed in the files since, or gives
	// someone access on top of it, fails with a *ChangedError, before it
	// changes anything. Without it the files are taken as they are, and
	// settings made by hand are never dropped.
	Seen *Seen
}

// Seen is the configuration as the window showed it.
type Seen struct {
	Settings Settings
	People   []Person
	// Drop are the settings made by hand (Read) that the person agreed to
	// lose with this change, which writes config.toml again.
	Drop []string
}

// ChangedError is a change that was not made: the files are not as the
// person saw them any more, and it would undo what was changed there.
type ChangedError struct {
	What string // what was changed meanwhile, as the start of a sentence
}

func (e *ChangedError) Error() string {
	return e.What + " changed meanwhile, outside this window, so nothing was changed now"
}

func (a Admin) config() string { return a.G.Layout.Config() }

// Write writes the configuration of s with init --force, as the GUI writes
// it: no user of init's own, folders that gosftpd never creates, the
// people's connections closed when they are disabled or removed, and the
// audit log in the state directory. A folder that is missing now is written
// all the same, with a warning: gosftpd does not start until it is back.
// init refuses an invalid configuration and then leaves the old file as it
// was.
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
		"--no-user", "--no-create", "--allow-missing", "--disconnect-removed-users", "--audit-output", l.AuditLog(),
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
		s.Folders = append(s.Folders, Folder{Name: name, Path: m.Path, ReadOnly: m.ReadOnly, Create: m.Create})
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

// mayWrite refuses to write config.toml again when that would undo what
// was changed in it by hand: settings that are not the ones the person
// saw, or made by hand and not among those they agreed to lose.
func (a Admin) mayWrite(now Settings, byHand []string) error {
	var drop []string
	if a.Seen != nil {
		if !settingsEqual(now, a.Seen.Settings) {
			return &ChangedError{What: "The settings were"}
		}
		drop = a.Seen.Drop
	}
	if i := slices.IndexFunc(byHand, func(k string) bool { return !slices.Contains(drop, k) }); i >= 0 {
		return &ChangedError{What: "The setting " + byHand[i] + " was"}
	}
	return nil
}

// Validate is config validate --check-fs: whether gosftpd would start
// with the configuration as it is.
func (a Admin) Validate(ctx context.Context) error {
	_, _, err := a.G.run(ctx, nil, "config", "validate", "--check-fs", "--config", a.config())
	return err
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
	case strings.ContainsFunc(key, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }):
		return errors.New("the public key holds a line break: paste one key, which is one line")
	}
	typed := false
	fields := strings.Fields(key)
	for i, f := range fields {
		if !slices.ContainsFunc(keyTypes, func(t string) bool { return strings.HasPrefix(f, t) }) {
			continue // an option, the key itself or a word of the comment
		}
		if i+1 < len(fields) && wholeKey(f, fields[i+1]) {
			return nil
		}
		typed = true
	}
	if typed {
		return errors.New("a part of the public key is missing: paste the whole line in one piece, " +
			"from its type, such as ssh-ed25519, to its end")
	}
	return errors.New("that is not a public key: paste the whole line, which begins with its type, such as ssh-ed25519")
}

// wholeKey reports whether blob, the base64 text after the type typ in an
// authorized_keys line, is a whole key: fields that each begin with their
// length, the first of which repeats the type.
func wholeKey(typ, blob string) bool {
	if strings.Contains(typ, "-cert-") { // which has other fields too
		return true
	}
	b, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return false
	}
	n := 0
	for ; len(b) > 0; n++ {
		if len(b) < 4 {
			return false
		}
		size := int64(binary.BigEndian.Uint32(b))
		b = b[4:]
		if size > int64(len(b)) || n == 0 && string(b[:size]) != typ {
			return false
		}
		b = b[size:]
	}
	return n > 1
}

// passwordChars are the characters of a generated password: 32, none of
// which looks like another (no l, 1, o or 0).
const passwordChars = "abcdefghijkmnpqrstuvwxyz23456789"

// GeneratePassword returns 20 of passwordChars from crypto/rand, 100 bits,
// in groups of four, which are easy to read out and to type.
func GeneratePassword() string {
	var b [20]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	var out strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			out.WriteByte('-')
		}
		out.WriteByte(passwordChars[int(c)%len(passwordChars)]) // 256 is a multiple of 32
	}
	return out.String()
}

// NameRule says which names gosftpd takes.
const NameRule = "lowercase letters, digits, dots, hyphens and underscores, at most 32, the first a letter or digit"

// validName matches the names gosftpd takes (auth.ValidUserName).
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// CheckName refuses a name that gosftpd does not take, and suggests one
// that it does.
func CheckName(name string) error {
	if name == "" {
		return errors.New("give the person a name")
	}
	if validName.MatchString(name) {
		return nil
	}
	msg := fmt.Sprintf("the name %q cannot be used. A name has %s", name, NameRule)
	if n := SuggestName(name); n != "" {
		msg += ": for example " + n
	}
	return errors.New(msg)
}

// SuggestName makes name one that gosftpd takes: "Ben Miller" becomes
// ben.miller. "" when nothing of it can be kept.
func SuggestName(name string) string {
	n := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		case unicode.IsSpace(r):
			return '.'
		}
		return -1
	}, strings.ToLower(Latin(strings.TrimSpace(name))))
	n = strings.TrimLeft(n, "._-")
	n = strings.TrimRight(n[:min(len(n), 32)], "._-")
	if !validName.MatchString(n) {
		return ""
	}
	return n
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
	if err := a.mayWrite(s, byHand); err != nil {
		return false, "", err
	}
	s.PasswordLogins = on
	warnings, err = a.Write(ctx, s)
	return err == nil, warnings, err
}

// passwordLoginsOff turns password logins off again after a change that
// turned them on and then failed: they are on only while someone has a
// password.
func (a Admin) passwordLoginsOff(ctx context.Context) {
	a.Seen = nil // the file is as this change left it
	_, _, _ = a.passwordLogins(ctx, false)
}

// find returns the person named name, and whether there is one.
func find(ps []Person, name string) (Person, bool) {
	i := slices.IndexFunc(ps, func(p Person) bool { return p.Name == name })
	if i < 0 {
		return Person{}, false
	}
	return ps[i], true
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
	if err := CheckName(name); err != nil {
		return "", err
	}
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	if len(access) == 0 {
		return "", errNoAccess
	}
	// Before config.toml is written again for someone gosftpd refuses.
	if err := a.newName(ctx, name); err != nil {
		return "", err
	}
	turned, w1, err := a.passwordLogins(ctx, true)
	if err != nil {
		return w1, err
	}
	args := append([]string{"user", "add", name, "--password-stdin", "--write", "--config", a.config()}, accessArgs(access)...)
	_, w2, err := a.G.run(ctx, strings.NewReader(password+"\n"), args...)
	if err != nil && turned {
		a.passwordLoginsOff(ctx)
	}
	return w1 + w2, err
}

// AddWithKey adds a person who logs in with key, an authorized_keys line.
func (a Admin) AddWithKey(ctx context.Context, name, key string, access map[string]string) (warnings string, err error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	key = strings.TrimSpace(key)
	if err := CheckKey(key); err != nil {
		return "", err
	}
	if len(access) == 0 {
		return "", errNoAccess
	}
	if err := a.newName(ctx, name); err != nil {
		return "", err
	}
	args := append([]string{"user", "add", name, "--key", key, "--write", "--config", a.config()}, accessArgs(access)...)
	_, warnings, err = a.G.run(ctx, nil, args...)
	return warnings, err
}

// SetAccess replaces what the person may do: folder name to permissions,
// none when access is empty. People who are connected keep the access
// they had until they disconnect (ADR 0005).
func (a Admin) SetAccess(ctx context.Context, name string, access map[string]string) (warnings string, err error) {
	if err := a.known(ctx, name); err != nil {
		return "", err
	}
	return a.setAccess(ctx, name, access)
}

func (a Admin) setAccess(ctx context.Context, name string, access map[string]string) (warnings string, err error) {
	args := append([]string{"user", "set", name, "--config", a.config()}, accessArgs(access)...)
	_, warnings, err = a.G.run(ctx, nil, args...)
	return warnings, err
}

// sawAccess reports whether access is what the window showed of the
// person named name, if it is known what it showed.
func (a Admin) sawAccess(name string, access map[string]string) bool {
	if a.Seen == nil {
		return true
	}
	p, _ := find(a.Seen.People, name)
	return maps.Equal(p.Access, access)
}

func accessChanged(name string) error { return &ChangedError{What: "What " + name + " may do was"} }

// asSeen reports whether there is a person named name. It fails, so that a
// change which gives someone access is not made, when the configuration is
// not what the window showed any more: other settings, which say what the
// names of the folders stand for, or another access or way to sign in of
// that person. A change that only takes access away (Disable, Remove)
// needs no such check.
func (a Admin) asSeen(ctx context.Context, name string) (there bool, err error) {
	if a.Seen != nil {
		now, _, err := a.Read(ctx)
		if err != nil {
			return false, err
		}
		if !settingsEqual(now, a.Seen.Settings) {
			return false, &ChangedError{What: "The settings were"}
		}
	}
	ps, err := a.People(ctx)
	if err != nil {
		return false, err
	}
	p, there := find(ps, name)
	if !there || a.Seen == nil {
		return there, nil
	}
	if !a.sawAccess(name, p.Access) {
		return true, accessChanged(name)
	}
	seen, _ := find(a.Seen.People, name)
	seen.Status = p.Status // changes by itself, once they expire
	if !reflect.DeepEqual(p, seen) {
		return true, &ChangedError{What: "How " + name + " signs in was"}
	}
	return true, nil
}

// known refuses a change of the person named name when there is nobody of
// that name, or they are not as the window showed them.
func (a Admin) known(ctx context.Context, name string) error {
	there, err := a.asSeen(ctx, name)
	if err == nil && !there {
		return fmt.Errorf("there is no person named %s any more", name)
	}
	return err
}

// newName refuses to add a person whose name somebody has.
func (a Admin) newName(ctx context.Context, name string) error {
	there, err := a.asSeen(ctx, name)
	if there {
		return fmt.Errorf("there is a person named %s already", name)
	}
	return err
}

// SetPassword gives the person a new password, turning password logins on
// first if nobody had a password.
func (a Admin) SetPassword(ctx context.Context, name, password string) (warnings string, err error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	if err := a.known(ctx, name); err != nil {
		return "", err
	}
	turned, w1, err := a.passwordLogins(ctx, true)
	if err != nil {
		return w1, err
	}
	_, w2, err := a.G.run(ctx, strings.NewReader(password+"\n"), "user", "set", name, "--password-stdin", "--config", a.config())
	if err != nil && turned {
		a.passwordLoginsOff(ctx)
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
	if err := a.known(ctx, name); err != nil {
		return "", err
	}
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
	a.Seen = nil // nobody was asked about what this would drop
	w2 := ""
	ps, err := a.People(ctx)
	if err == nil && !anyPassword(ps) {
		_, w2, err = a.passwordLogins(ctx, false)
	}
	if err != nil {
		why := err.Error()
		if _, ok := errors.AsType[*ChangedError](err); ok {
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
// has it, since a grant for a folder that is not shared makes the
// configuration invalid. It refuses to remove the last folder: a
// configuration needs one.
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
	if err := a.mayWrite(old, byHand); err != nil {
		return "", err
	}
	ps, err := a.People(ctx)
	if err != nil {
		return "", err
	}
	type loss struct {
		name string
		keep map[string]string
	}
	var losses []loss
	for _, p := range ps {
		keep := maps.Clone(p.Access)
		maps.DeleteFunc(keep, func(name, _ string) bool {
			return !slices.ContainsFunc(s.Folders, func(f Folder) bool { return f.Name == name })
		})
		if len(keep) == len(p.Access) {
			continue
		}
		if !a.sawAccess(p.Name, p.Access) {
			return "", accessChanged(p.Name)
		}
		losses = append(losses, loss{p.Name, keep})
	}
	var b strings.Builder
	for _, l := range losses {
		w, err := a.setAccess(ctx, l.name, l.keep)
		b.WriteString(w)
		if err != nil {
			return b.String(), fmt.Errorf("taking the removed folders from %s: %w", l.name, err)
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
