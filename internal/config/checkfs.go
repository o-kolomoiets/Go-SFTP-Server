// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// CheckFS checks the environment the configuration refers to: mount
// directories, host keys, authorized_keys files and the permissions of every
// file gosftpd trusts (ROADMAP §6.5). A mount whose disk does not answer
// disks is an error. Call it after Validate.
func (c *Config) CheckFS(disks *Disks) (warnings []string, err error) {
	warnings, _, err = c.checkFS(false, nil, disks.Silent(c.MountPaths()))
	return warnings, err
}

// MountPaths returns the paths of all mounts.
func (c *Config) MountPaths() []string {
	paths := make([]string, 0, len(c.Mounts))
	for _, name := range sortedKeys(c.Mounts) {
		paths = append(paths, c.Mounts[name].Path)
	}
	return paths
}

// LiveMount is a mount that connections of an earlier configuration still
// use (see CheckFSReload).
type LiveMount struct {
	Name, Path string
	ReadOnly   bool
}

// CheckFSReload is CheckFS for a configuration reload. The contents and
// permissions of host keys and authorized_keys files are not checked here:
// on reload a broken one must not block the rest (ADR 0005, ADR 0008), so
// their readers check them. Where they lie is checked, as for every trusted
// file. A mount that fails its checks is
// a warning and is returned in unavailable, so that one mount (a disk that
// is not mounted, say) does not block the rest of the reload; its users
// find it unavailable. Trusted files are also checked against live: the
// mounts that open connections still use, since they may still write them.
// silent are the mount paths, of live too, whose disk does not answer
// (Disks): they are not looked at, and the mount table keeps such a mount
// or leaves it out.
func (c *Config) CheckFSReload(live []LiveMount, silent []string) (warnings, unavailable []string, err error) {
	return c.checkFS(true, live, silent)
}

func (c *Config) checkFS(reload bool, live []LiveMount, silent []string) (warnings, unavailable []string, err error) {
	p := &problems{}
	for _, f := range c.Files {
		fi, err := os.Stat(f)
		if err != nil {
			p.errorf(f, "%v", err)
			continue
		}
		if err := checkOwner(f, fi); err != nil {
			p.errs = append(p.errs, err)
		}
		if worldReadable(fi) {
			p.warnf(f, "readable by all users; consider chmod o-r")
		}
	}
	// The atmoz users file holds passwords: it gets the same warning, with
	// a fix that keeps it readable to gosftpd, which in the image does not
	// own it.
	for _, f := range c.Inlined {
		if !f.Secret {
			continue
		}
		if fi, err := os.Stat(f.Path); err == nil && worldReadable(fi) {
			p.warnf(f.What+" "+f.Path, "readable by all users, and it holds passwords or their hashes; let only gosftpd's group read it: chown root:%d and chmod 0640 the file (for a bind mount, the host file)", os.Getegid())
		}
	}
	unavailable = c.checkMounts(p, reload, silent)
	if !reload {
		c.checkHostKeys(p)
		c.checkUsers(p)
		c.checkHooks(p) // on reload, cli keeps or leaves out a hook instead
	}
	c.checkAudit(p)
	c.checkTrusted(p, live, silent)
	warnings, err = p.result()
	return warnings, unavailable, err
}

// checkMounts checks every mount directory. With reload, a mount's errors
// are warnings and the mount is returned as unavailable.
func (c *Config) checkMounts(p *problems, reload bool, silent []string) (unavailable []string) {
	for _, name := range sortedKeys(c.Mounts) {
		if slices.Contains(c.Unavailable, name) {
			continue
		}
		mp := &problems{}
		switch path := c.Mounts[name].Path; {
		case !slices.Contains(silent, path):
			c.checkMount(mp, name, reload)
		case !reload:
			mp.errorf(c.mountKey(name), "%s", vfs.NoAnswer(hostDir(path)))
		}
		p.warns = append(p.warns, mp.warns...)
		switch {
		case len(mp.errs) == 0:
		case !reload:
			p.errs = append(p.errs, mp.errs...)
		default:
			for _, err := range mp.errs {
				p.warns = append(p.warns, err.Error()+"; the mount is unavailable until this is fixed")
			}
			unavailable = append(unavailable, name)
		}
	}
	return unavailable
}

// checkMount checks the directory of the mount name. On a reload it does not
// try to open it: the mount table does, which may still have it open from
// before, and under Landlock a new one opens only after a restart.
func (c *Config) checkMount(p *problems, name string, reload bool) {
	m, k := c.Mounts[name], c.mountKey(name)
	dir := hostDir(m.Path)
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && m.Create:
		if m.RequireMountpoint {
			p.errorf(k, "%s does not exist, so it cannot be a mount point (require_mountpoint = true)", dir)
			return
		}
		if !m.ReadOnly {
			warnReadOnlyFS(p, k, m.Path, existingAncestor(dir))
		}
		return
	case errors.Is(err, fs.ErrNotExist):
		p.errorf(k, "%s does not exist (set create = true to create it)", dir)
		return
	case err != nil:
		p.errorf(k, "%v", err)
		return
	case !fi.IsDir():
		p.errorf(k, "%s is not a directory", dir)
		return
	}
	if m.RequireMountpoint && !checkMountpoint(p, key("mounts", name, "require_mountpoint"), dir, fi) {
		return // what is below the disk that is missing may well be closed
	}
	if !reload {
		if err := vfs.CheckDir(dir); err != nil {
			p.errorf(k, "%v", err)
			return
		}
	}
	if !m.ReadOnly {
		warnReadOnlyFS(p, k, m.Path, dir)
	}
}

// mountKey names a mount in messages.
func (c *Config) mountKey(name string) string {
	switch {
	case c.AnyUser != nil:
		return "--dir " + name
	case c.Atmoz:
		return AtmozKey(c.Mounts[name])
	}
	return key("mounts", name, "path")
}

// readOnlyFS reports whether a path lies on a file system mounted
// read-only; tests replace it, since they cannot mount one.
var readOnlyFS = statfsReadOnly

// warnReadOnlyFS warns when the directory of a writable mount, at path, is
// on a read-only file system: uploads would fail with a bare "Failure" and
// nothing in the log. Under systemd, ProtectSystem=strict does that to every
// path outside ReadWritePaths= (ADR 0011). dir is the mount's directory,
// or the nearest existing one above it while it is still to be created.
func warnReadOnlyFS(p *problems, k, path, dir string) {
	if ro, err := readOnlyFS(dir); err == nil && ro {
		p.warnf(k, "%s is on a read-only file system; uploads will fail (under systemd: add it to ReadWritePaths=, docs/install.md)", path)
	}
}

// existingAncestor returns the nearest directory above dir that exists.
func existingAncestor(dir string) string {
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
}

// checkTrusted refuses files gosftpd trusts inside a mount that clients can
// write to: a client could change the configuration, add a key or a user,
// or rewrite the audit log, and a reload would apply it. Host keys and
// configuration files, which can hold password hashes, must not be in any
// mount, since clients could read them. live are mounts of earlier
// configurations that open connections still use.
func (c *Config) checkTrusted(p *problems, live []LiveMount, silent []string) {
	type trusted struct {
		path, what string
		secret     bool // refused in read-only mounts too
		private    bool // warned about in read-only mounts
	}
	var files []trusted
	for _, f := range c.Files {
		files = append(files, trusted{f, "the configuration file", true, false})
	}
	for _, f := range c.Server.HostKeys {
		files = append(files, trusted{f, "the host key", true, false})
		for _, g := range []string{f + ".next", f + ".old"} {
			if _, err := os.Lstat(g); err == nil {
				files = append(files, trusted{g, "a host key", true, false})
			}
		}
		if c.Server.HostCertificates {
			for _, g := range []string{f + "-cert.pub", f + ".next-cert.pub"} {
				if _, err := os.Lstat(g); err == nil {
					files = append(files, trusted{g, "a host certificate", false, false})
				}
			}
		}
	}
	if c.AnyUser != nil {
		files = append(files, trusted{c.AnyUser.AuthorizedKeysFile, "the authorized_keys file", false, false})
	}
	for _, name := range sortedKeys(c.Users) {
		if f := c.Users[name].AuthorizedKeysFile; f != "" {
			files = append(files, trusted{f, "the authorized_keys file of " + name, false, false})
		}
	}
	if f := c.Auth.TrustedUserCAKeysFile; f != "" {
		files = append(files, trusted{f, "the trusted CA keys", false, false})
	}
	if f := c.Auth.RevokedKeysFile; f != "" {
		files = append(files, trusted{f, "the revoked keys", false, false})
	}
	if out := c.Audit.Output; out != "" && out != "stdout" {
		files = append(files, trusted{out, "the audit log", false, true})
	}
	for _, f := range c.Inlined {
		files = append(files, trusted{f.Path, f.What, f.Secret, false})
	}
	for _, f := range c.hookFiles() {
		files = append(files, trusted{f, "a file of a hook", true, false})
	}
	type mount struct {
		key, path string
		readOnly  bool
	}
	var mounts []mount
	for _, name := range sortedKeys(c.Mounts) {
		mounts = append(mounts, mount{c.mountKey(name), c.Mounts[name].Path, c.Mounts[name].ReadOnly})
	}
	for _, l := range live {
		same := slices.ContainsFunc(mounts, func(m mount) bool { return m.path == l.Path && m.readOnly == l.ReadOnly })
		if !same {
			mounts = append(mounts, mount{"mount " + strconv.Quote(l.Name) + " of open connections", l.Path, l.ReadOnly})
		}
	}
	mi := readMountInfo()
	for _, m := range mounts {
		inside := func(file string) bool { return insideMount(file, m.path, mi) }
		if slices.Contains(silent, m.path) { // by its path only
			inside = func(file string) bool { return vfs.PathsOverlap(file, m.path) }
		}
		for _, f := range files {
			if !inside(f.path) {
				continue
			}
			switch {
			case !m.readOnly:
				p.errorf(m.key, "covers %s (%s): clients could change it; serve another directory", f.what, f.path)
			case f.secret:
				p.errorf(m.key, "covers %s (%s): clients could read it; serve another directory", f.what, f.path)
			case f.private:
				p.warnf(m.key, "covers %s (%s): clients can read it", f.what, f.path)
			}
		}
	}
}

// insideMount reports whether file lies in the directory of a mount: by
// path, after resolving symlinks, or by where both lie on their filesystem,
// since a bind mount shows one directory at two paths (Linux).
func insideMount(file, mountPath string, mi mountInfo) bool {
	if vfs.PathsOverlap(file, mountPath) {
		return true
	}
	rf, err := filepath.EvalSymlinks(file)
	if err != nil {
		rf, err = filepath.EvalSymlinks(filepath.Dir(file)) // a file still to be created
		rf = filepath.Join(rf, filepath.Base(file))
	}
	rd, derr := filepath.EvalSymlinks(hostDir(mountPath))
	if err != nil || derr != nil {
		return false
	}
	if vfs.PathsOverlap(rf, rd) {
		return true
	}
	fdev, frel, fok := mi.locate(rf)
	ddev, drel, dok := mi.locate(rd)
	return fok && dok && fdev == ddev && vfs.PathsOverlap(frel, drel)
}

// mountInfo lists the mounts of the process: device, the directory of the
// filesystem that is mounted, and where.
type mountInfo []struct{ dev, root, point string }

// locate returns the filesystem path lies on and its path within it.
func (mi mountInfo) locate(path string) (dev, rel string, ok bool) {
	best := -1
	for _, m := range mi {
		var rest string
		switch {
		case m.point == "/":
			rest = path
		case path == m.point || strings.HasPrefix(path, m.point+"/"):
			rest = path[len(m.point):]
		default:
			continue
		}
		if len(m.point) > best {
			best, dev, rel = len(m.point), m.dev, filepath.Join(m.root, rest)
		}
	}
	return dev, rel, best >= 0
}

// AtmozKey names a mount of atmoz mode in messages, which never show its
// internal name: by the user's directory.
func AtmozKey(m *Mount) string { return "atmoz directory " + m.Path }

// checkMountpoint fails, and returns false, if dir is on the same
// filesystem as its parent: the disk meant to be mounted there is missing
// (ROADMAP §6.1 item 9).
func checkMountpoint(p *problems, k, dir string, fi fs.FileInfo) bool {
	parent, err := os.Stat(filepath.Dir(dir))
	if err != nil {
		p.errorf(k, "%v", err)
		return false
	}
	same, known := sameDevice(fi, parent)
	switch {
	case !known:
		p.warnf(k, "cannot be checked on %s", runtime.GOOS)
	case same:
		p.errorf(k, "%s is not a mount point (it is on the same filesystem as its parent); is the disk mounted?", dir)
		return false
	}
	return true
}

func (c *Config) checkHostKeys(p *problems) {
	for _, path := range c.Server.HostKeys {
		c.checkHostKey(p, path, false)
		// Next and previous keys of a rotation (ADR 0008).
		for _, f := range []string{path + ".next", path + ".old"} {
			if _, err := os.Lstat(f); err == nil {
				c.checkHostKey(p, f, true)
			}
		}
	}
}

func (c *Config) checkHostKey(p *problems, path string, rotation bool) {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && c.Server.HostKeyAutoGenerate && !rotation:
		if _, err := os.Stat(filepath.Dir(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			p.errorf("server.host_keys", "%v", err)
		}
	case errors.Is(err, fs.ErrNotExist) && !rotation:
		p.errorf("server.host_keys", "%s does not exist (create it with gosftpd hostkey generate --out %s, or set host_key_auto_generate = true)", path, path)
	case err != nil:
		p.errorf("server.host_keys", "%v", err)
	case runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0:
		p.errorf("server.host_keys", "%s: permissions %04o are too open; fix with: chmod 600 %s", path, fi.Mode().Perm(), path)
	default:
		if err := checkOwner(path, fi); err != nil {
			p.errs = append(p.errs, err)
		}
	}
}

func (c *Config) checkUsers(p *problems) {
	files := map[string]string{} // path -> key, checked once
	for _, name := range sortedKeys(c.Users) {
		if f := c.Users[name].AuthorizedKeysFile; f != "" && c.Auth.HasMethod(auth.MethodPublicKey) {
			if _, ok := files[f]; !ok {
				files[f] = key("users", name, "authorized_keys_file")
			}
		}
	}
	if c.AnyUser != nil && c.AnyUser.AuthorizedKeysFile != "" {
		files[c.AnyUser.AuthorizedKeysFile] = "--authorized-keys"
	}
	if c.Auth.HasMethod(auth.MethodPublicKey) {
		for f, k := range map[string]string{
			c.Auth.TrustedUserCAKeysFile: "auth.trusted_user_ca_keys_file",
			c.Auth.RevokedKeysFile:       "auth.revoked_keys_file",
		} {
			if _, ok := files[f]; f != "" && !ok {
				files[f] = k
			}
		}
	}
	for _, f := range sortedKeys(files) {
		k := files[f]
		fi, err := os.Stat(f)
		if err != nil {
			p.errorf(k, "%v", err)
			continue
		}
		if err := checkOwner(f, fi); err != nil {
			p.errorf(k, "%v", err)
		}
		// Not parsed here: Authenticator reads each file once, which also
		// keeps a pipe (--authorized-keys <(...)) usable.
	}
}

func (c *Config) checkAudit(p *problems) {
	out := c.Audit.Output
	if out == "stdout" || out == "" {
		return
	}
	if fi, err := os.Stat(out); err == nil && fi.IsDir() {
		p.errorf("audit.output", "%s is a directory", out)
		return
	}
	if fi, err := os.Stat(filepath.Dir(out)); err != nil || !fi.IsDir() {
		p.errorf("audit.output", "directory %s does not exist", filepath.Dir(out))
	}
}

// readAuthorizedKeys parses an authorized_keys file.
func readAuthorizedKeys(path string) ([]auth.Key, []string, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, nil, err
	}
	keys, warns := auth.ParseAuthorizedKeys(data, path)
	return keys, warns, nil
}

// errNoKeys is returned when an authorized_keys file has no usable key.
var errNoKeys = errors.New("contains no usable keys")

func noKeysError(path string) error { return fmt.Errorf("%s %w", path, errNoKeys) }
