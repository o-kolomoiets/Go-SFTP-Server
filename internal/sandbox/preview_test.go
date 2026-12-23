// SPDX-License-Identifier: Apache-2.0

package sandbox

import (
	"io/fs"
	"slices"
	"testing"

	"github.com/o-kolomoiets/go-sftp-server/internal/config"
)

// TestPreviewFS: config validate sees the directories that serve creates
// for mounts with create = true before it computes the rules, and warns
// as serve does: gosftpd init's share next to gosftpd.toml makes the
// directory shared.
func TestPreviewFS(t *testing.T) {
	t.Parallel()
	m := newMemFS(t).files("/home/u/proj/gosftpd.toml").dirs("/home/u/proj/users.d", "/mnt/data").symlink("/data", "/mnt/data")
	c := config.Default()
	c.File, c.Files = native("/home/u/proj/gosftpd.toml"), []string{native("/home/u/proj/gosftpd.toml")}
	c.Include = []string{"users.d/*.toml"}
	c.AddMount("share", native("/home/u/proj/share")).Create = true
	c.AddMount("homes", native("/srv/new/homes/{user}")).Create = true
	c.AddMount("linked", native("/data/up/load")).Create = true
	c.AddMount("later", native("/srv/later")) // not created: serve fails
	in := Input{Config: c, FS: m, ProcSelfFD: -1}
	checkPlan(t, compute(t, in), []string{"dir /home/u/proj " + ro})

	pfs := newPreviewFS(m, c)
	in.FS = pfs
	checkPlan(t, compute(t, in), []string{
		"file /home/u/proj/gosftpd.toml " + rfile,
		"dir /home/u/proj/users.d " + ro,
		"dir /home/u/proj/share " + rw,
		"dir /srv/new/homes " + rw,
		"dir /mnt/data/up/load " + rw,
	}, "configuration: Landlock covers only the file gosftpd.toml in /home/u/proj, which holds share"+shared)

	for path, want := range map[string][]string{
		"/home/u/proj": {"gosftpd.toml", "share", "users.d"},
		"/srv":         {"new"},
		"/srv/new":     {"homes"},
		"/data":        {"up"},
		"/data/up":     {"load"},
	} {
		names, err := pfs.ReadDir(native(path))
		slices.Sort(names)
		if err != nil || !slices.Equal(names, want) {
			t.Errorf("ReadDir(%s) = %v, %v; want %v", path, names, err, want)
		}
	}
	if r, err := pfs.EvalSymlinks(native("/data/up")); err != nil || r != native("/mnt/data/up") {
		t.Errorf("EvalSymlinks(/data/up) = %q, %v", r, err)
	}
	if info, err := pfs.Lstat(native("/srv/new/homes")); err != nil || !info.IsDir() {
		t.Errorf("Lstat(/srv/new/homes) = %v, %v", info, err)
	}
	for _, path := range []string{"/srv/later", "/srv/new/homes/alice", "/home/u/proj/share/x"} {
		if _, err := pfs.Stat(native(path)); err == nil {
			t.Errorf("Stat(%s) found a directory that serve does not create", path)
		}
	}
}

// silentFS is a file system with a directory whose disk does not answer:
// who looks at it, or below it, would wait for ever.
type silentFS struct {
	FS
	t   *testing.T
	dir string
}

func (f silentFS) look(path string) error {
	if beneath(path, f.dir) {
		f.t.Errorf("%s is looked at", path)
		return fs.ErrInvalid
	}
	return nil
}

func (f silentFS) Lstat(path string) (Info, error) {
	if err := f.look(path); err != nil {
		return Info{}, err
	}
	return f.FS.Lstat(path)
}

func (f silentFS) Stat(path string) (Info, error) {
	if err := f.look(path); err != nil {
		return Info{}, err
	}
	return f.FS.Stat(path)
}

func (f silentFS) ReadDir(path string) ([]string, error) {
	if err := f.look(path); err != nil {
		return nil, err
	}
	return f.FS.ReadDir(path)
}

func (f silentFS) EvalSymlinks(path string) (string, error) {
	if err := f.look(path); err != nil {
		return "", err
	}
	return f.FS.EvalSymlinks(path)
}

// TestUnavailableNotLookedAt: the directory of an unavailable mount is not
// looked at, wherever it lies, since its disk may not answer. It counts as
// an entry that is not gosftpd's.
func TestUnavailableNotLookedAt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mount string // the mount's path
		rules       []string
		warnings    []string
	}{
		{
			"next to the configuration", "/etc/gosftpd/nas",
			[]string{"file /etc/gosftpd/config.toml " + rfile, "dir /var/log/gosftpd " + waudit},
			[]string{"configuration: Landlock covers only the file config.toml in /etc/gosftpd, which holds nas" + shared},
		},
		{
			"next to the audit log", "/var/log/gosftpd/nas",
			[]string{"dir /etc/gosftpd " + ro, "file /var/log/gosftpd/audit.jsonl " + wfile},
			[]string{"audit.output: Landlock covers only the file audit.jsonl in /var/log/gosftpd, which holds nas: " + rotWarn},
		},
		{
			"next to rotated logs, with a copy's name", "/var/log/gosftpd/old/audit.jsonl.2",
			[]string{"dir /etc/gosftpd " + ro, "file /var/log/gosftpd/audit.jsonl " + wfile},
			[]string{"audit.output: Landlock covers only the file audit.jsonl in /var/log/gosftpd, which holds old: " + rotWarn},
		},
		{"elsewhere", "/mnt/nas", []string{"dir /etc/gosftpd " + ro, "dir /var/log/gosftpd " + waudit}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMemFS(t).files("/etc/gosftpd/config.toml", "/var/log/gosftpd/audit.jsonl", "/var/log/gosftpd/old/audit.jsonl.1").dirs(tc.mount)
			c := config.Default()
			c.File, c.Files = native("/etc/gosftpd/config.toml"), []string{native("/etc/gosftpd/config.toml")}
			c.Audit.Output = native("/var/log/gosftpd/audit.jsonl")
			c.AddMount("nas", native(tc.mount+"/{user}")).Create = true
			c.Unavailable = []string{"nas"}
			fsys := silentFS{m, t, native(tc.mount)}
			checkPlan(t, compute(t, Input{Config: c, FS: newPreviewFS(fsys, c), ProcSelfFD: -1}), tc.rules, tc.warnings...)
		})
	}
}
