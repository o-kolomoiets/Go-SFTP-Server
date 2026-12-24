// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"
)

// TestFaultWorker is the part of test/faults that runs in a process of its
// own, since a panic may end it. Gosftpd is compiled there with a possible
// panic in front of every statement. The test reads the numbers of places
// from standard input. For each it starts a server, lets the place panic
// while the server is used, and writes to file descriptor 3 what came of it.
// For the number 0 no place panics, and it writes which are reached.
func TestFaultWorker(t *testing.T) {
	scenario, ok := map[string]faultScenario{
		"requests":                  faultyRequests,
		"reload":                    faultyReload,
		"reload with a silent disk": faultyReloadSilentDisk,
	}[os.Getenv("GOSFTPD_FAULTS")]
	if !ok {
		t.Skip("a part of test/faults")
	}
	with := faultClients{alice: newSigner(t), bob: newSigner(t)}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close") // the goroutines of a connection would count as left behind
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	with.hook = hook.URL

	results := json.NewEncoder(os.NewFile(3, "results"))
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		n, err := strconv.ParseInt(in.Text(), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		var res fault.Result
		var places []int64
		reached := false
		during := func(f func()) bool {
			fault.Arm(n)
			f()
			reached = fault.Disarm()
			return reached
		}
		if n == 0 {
			during = func(f func()) bool {
				places = fault.Record(f)
				return false
			}
		}
		// The end of the subtest stops the server, which counts too.
		if !t.Run(in.Text(), func(t *testing.T) { scenario(t, with, during, &res) }) {
			res.Add(fault.Failed, "see the output of the test")
		}
		res.Reached, res.Places = reached, places
		if err := results.Encode(res); err != nil {
			t.Fatal(err)
		}
	}
}

// A faultScenario starts a server and calls during with the part in which a
// place may panic; during returns whether one has. Then it notes in res all
// that ADR 0016 does not allow a panic to do.
type faultScenario func(t *testing.T, with faultClients, during func(func()) bool, res *fault.Result)

// faultClients are the keys of the clients, and a URL for webhooks.
type faultClients struct {
	alice, bob ssh.Signer
	hook       string
}

// reported checks that the log has one report of a panic, if there was one.
func (ts *testServer) reported(panicked bool, res *fault.Result) {
	want := 0
	if panicked {
		want = 1
	}
	log := ts.stderr.String()
	if n := strings.Count(log, `msg="internal error`); n != want {
		res.Add(fault.Unreported, fmt.Sprintf("%d reports in the log", n))
	}
	if res.Harm != fault.None {
		res.Log += log
	}
}

// goroutinesLeft waits for the goroutines above the number base to end, and
// notes those that do not. Some wait for a file that nobody has any more, and
// that the garbage collector closes.
func goroutinesLeft(base int, res *fault.Result) {
	more := 0
	for i := range 600 {
		if more = runtime.NumGoroutine() - base; more <= 0 {
			return
		}
		if i%50 == 49 {
			runtime.GC()
		}
		time.Sleep(5 * time.Millisecond)
	}
	var stacks strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 1)
	res.Add(fault.Leaves, fmt.Sprintf("%d goroutines stay", more))
	res.Log += stacks.String()
}

// faultyRequests has three users do all that clients can do, all at once and
// with a reload in between. Only one connection may notice a panic. Then they
// do it all again, and nobody may notice anything.
func faultyRequests(t *testing.T, with faultClients, during func(func()) bool, res *fault.Result) {
	t.Helper()
	s := startUsedServer(t, with)
	s.settle(res)
	base := runtime.NumGoroutine()
	began, failed := time.Now(), []string(nil)
	panicked := during(func() {
		failed = s.round(true)
		s.settle(res)
	})
	if len(failed) > 1 || len(failed) > 0 && !panicked {
		res.Add(fault.Breaks, failed...)
	}
	// It takes a quarter of a second. Clients give up after five.
	if took := time.Since(began).Round(100 * time.Millisecond); took > 4*time.Second {
		res.Add(fault.Breaks, "clients had to wait: "+took.String())
	}
	goroutinesLeft(base, res)
	if n := s.metric("gosftpd_panics_total"); panicked != (n == 1) {
		res.Add(fault.Unreported, fmt.Sprintf("gosftpd_panics_total is %v", n))
	}
	for _, f := range s.round(false) {
		res.Add(fault.Breaks, "afterwards, "+f)
	}
	s.settle(res)
	slots(s.addr, faultConns, "", "SSH-2.0-", res)
	slots(strings.TrimPrefix(s.admin, "http://"), 64, "GET /healthz HTTP/1.1\r\nHost: localhost\r\n\r\n", "HTTP/1.1 200 OK", res)
	s.settle(res)
	s.reported(panicked, res)
}

// usedServer is a server for faultyRequests.
type usedServer struct {
	*testServer
	with       faultClients
	dir, admin string
}

const (
	faultPassword = "correct horse"
	faultConns    = 5 // at once: just enough for a round
)

func startUsedServer(t *testing.T, with faultClients) *usedServer {
	t.Helper()
	s := &usedServer{with: with, dir: t.TempDir()}
	files(t, s.dir, map[string]string{
		"in/": "", "atomic/": "", "version/": "", "reject/": "", "home/": "", "state/": "",
		"hook.secret": strings.Repeat("s", 40),
	})
	salt := []byte("0123456789abcdef")
	b64 := base64.RawStdEncoding.EncodeToString
	hash := "$argon2id$v=19$m=8,t=1,p=1$" + b64(salt) + "$" + b64(argon2.IDKey([]byte(faultPassword), salt, 1, 8, 1, 32))
	conns := strconv.Itoa(faultConns)
	const access = `access = { in = "full", atomic = "full", version = "full", reject = "full", home = "full" }`
	conf := filepath.Join(s.dir, "gosftpd.toml")
	writeFile(t, conf, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["state/host_key"]
host_key_auto_generate = true
keepalive_interval = "1s"
landlock = "off"
[limits]
max_connections = `+conns+`
max_connections_per_ip = `+conns+`
max_preauth_connections = `+conns+`
max_sessions_per_conn = 8
[auth]
methods = ["publickey", "password"]
[auth.ban]
after_failures = 100
exempt = []
[audit]
output = "state/audit.log"
events = ["conn", "auth", "session", "transfer", "modify", "denied", "list", "stat"]
[metrics]
listen = "127.0.0.1:0"
[defaults]
min_free_space = "1MiB"
[mounts.in]
path = "`+s.dir+`/in"
[mounts.atomic]
path = "`+s.dir+`/atomic"
atomic_uploads = true
fsync = true
[mounts.version]
path = "`+s.dir+`/version"
on_conflict = "version"
[mounts.reject]
path = "`+s.dir+`/reject"
on_conflict = "reject"
max_file_size = "64KiB"
[mounts.home]
path = "`+s.dir+`/home/{user}"
create = true
on_conflict = "overwrite"
[users.alice]
authorized_keys = ["`+authorizedKey(with.alice)+`"]
`+access+`
[users.bob]
authorized_keys = ["`+authorizedKey(with.bob)+`"]
`+access+`
[users.carol]
password_hash = "`+hash+`"
`+access+`
[[hooks]]
name = "notify"
on = ["fs.upload", "fs.rename", "fs.remove", "fs.download"]
mounts = ["home"]
webhook = { url = "`+with.hook+`", secret_file = "hook.secret" }
[[hooks]]
name = "record"
on = ["fs.mkdir"]
mounts = ["home"]
exec = { argv = ["/bin/true"] }
`)
	procs := runtime.GOMAXPROCS(1) // so many passwords are checked at once: if one still counts, no other is
	s.testServer = startServe(t, "--config", conf, "--log-level", "debug")
	runtime.GOMAXPROCS(procs)
	s.panics = true
	m := regexp.MustCompile(`metrics: (http://\S+)/metrics`).FindStringSubmatch(s.stderr.String())
	if m == nil {
		t.Fatalf("no address of the metrics:\n%s", s.stderr.String())
	}
	s.admin = m[1]
	return s
}

// get returns a page of the admin listener, "" if it does not answer.
func (s *usedServer) get(path string) string {
	c := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	resp, err := c.Get(s.admin + path) //nolint:noctx // it has a timeout
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// metric returns the value of a metric, -1 if there is none.
func (s *usedServer) metric(name string) float64 {
	m := regexp.MustCompile(`(?m)^` + name + ` (.*)$`).FindStringSubmatch(s.get("/metrics"))
	if m == nil {
		return -1
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

// settle waits until all connections have ended and all hooks have run, as
// the metrics and the audit log have it, and notes what does not come.
func (s *usedServer) settle(res *fault.Result) {
	var left fault.Result
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		left = fault.Result{}
		switch n := s.metric("gosftpd_connections_active"); {
		case n < 0:
			left.Add(fault.Breaks, "the admin listener does not answer")
		case n > 0:
			left.Add(fault.Leaves, fmt.Sprintf("%v connections in the metrics", n))
		}
		if n := s.metric("gosftpd_hook_queue_length"); n > 0 {
			left.Add(fault.Breaks, fmt.Sprintf("%v events that no hook takes", n))
		}
		log, _ := os.ReadFile(filepath.Join(s.dir, "state", "audit.log"))
		for _, ev := range [][2]string{{"conn.accept", "conn.close"}, {"session.start", "session.end"}} {
			count := func(name string) int { return bytes.Count(log, []byte(`"event":"`+name+`"`)) }
			if a, z := count(ev[0]), count(ev[1]); a != z {
				left.Add(fault.Unreported, fmt.Sprintf("%d %s, %d %s", a, ev[0], z, ev[1]))
			}
		}
		if left.Harm == fault.None {
			return
		}
	}
	res.Add(left.Harm, left.Details...)
}

// slots notes when a listener no longer serves n connections at once, its
// limit, because one that has ended still counts. The server begins, or
// answers what say asks, with answer.
func slots(addr string, n int, say, answer string, res *fault.Result) {
	served := 0
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		served = 0
		var conns []net.Conn
		for range n {
			c, err := net.Dial("tcp", addr) //nolint:noctx // to this process
			if err != nil {
				break
			}
			conns = append(conns, c)
			_ = c.SetDeadline(time.Now().Add(time.Second))
			_, _ = io.WriteString(c, say)
			got := make([]byte, len(answer))
			if _, err := io.ReadFull(c, got); err != nil || string(got) != answer {
				break
			}
			served++
		}
		for _, c := range conns {
			c.Close()
		}
		if served == n {
			return
		}
	}
	res.Add(fault.Breaks, fmt.Sprintf("%s serves %d connections at once, not %d", addr, served, n))
}

// round has all users do all their requests, and returns what failed: one
// string for each connection.
func (s *usedServer) round(reload bool) (failed []string) {
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for user, auth := range map[string]ssh.AuthMethod{
		"alice": ssh.PublicKeys(s.with.alice), "bob": ssh.PublicKeys(s.with.bob), "carol": ssh.Password(faultPassword),
	} {
		wg.Go(func() {
			if err := s.use(user, auth); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed = append(failed, user+": "+strings.ReplaceAll(err.Error(), "\n", "; "))
			}
		})
	}
	wg.Go(func() { // clients that do not log in
		if c, err := s.dial("carol", ssh.Password("wrong")); err == nil {
			c.Close()
		}
		if c, err := net.Dial("tcp", s.addr); err == nil { //nolint:noctx // to this process
			c.Close()
		}
	})
	if reload {
		s.hup <- syscall.SIGHUP
		wg.Go(func() {
			s.get("/metrics")
			s.get("/readyz")
		})
	}
	wg.Wait()
	return failed
}

func (s *usedServer) dial(user string, auth ssh.AuthMethod) (*ssh.Client, error) {
	nc, err := net.DialTimeout("tcp", s.addr, 5*time.Second) //nolint:noctx // to this process
	if err != nil {
		return nil, err
	}
	_ = nc.SetDeadline(time.Now().Add(5 * time.Second)) // for all that it does
	conn, chans, reqs, err := ssh.NewClientConn(nc, s.addr, &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		ClientVersion: "SSH-2.0-OpenSSH_10.0", // which hears of all host keys
	})
	if err != nil {
		nc.Close()
		return nil, err
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// use has user do all requests in one connection, with four sessions at once.
func (s *usedServer) use(user string, auth ssh.AuthMethod) error {
	conn, err := s.dial(user, auth)
	if err != nil {
		return err
	}
	defer conn.Close()
	errs := make([]error, 5)
	var wg sync.WaitGroup
	for i, f := range []func() error{
		func() error { return useFiles(conn, user+"1") },
		func() error { return useFiles(conn, user+"2") },
		func() error { return resumeUpload(conn, "/in/"+user) },
		func() error { return useExtensions(conn) },
		func() error { return s.proveHostKey(conn) },
	} {
		wg.Go(func() { errs[i] = f() })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// steps keeps the first error of many requests. All of them are sent: after
// the end of a session the others fail at once.
type steps struct{ err error }

func (s *steps) ok(what string, err error) {
	if err != nil && s.err == nil {
		s.err = fmt.Errorf("%s: %w", what, err)
	}
}

func (s *steps) refused(what string, err error) {
	if err == nil && s.err == nil {
		s.err = fmt.Errorf("%s: not refused", what)
	}
}

// useFiles makes every request for files and directories in every mount, in
// a directory with the name dir.
func useFiles(conn *ssh.Client, dir string) error {
	c, err := sftp.NewClient(conn, sftp.UseConcurrentWrites(true))
	if err != nil {
		return err
	}
	defer c.Close()
	const (
		noTrunc = os.O_WRONLY | os.O_CREATE // as WinSCP and scp open files
		create  = noTrunc | os.O_TRUNC
	)
	putAs := func(flags int, name, data string) error {
		f, err := c.OpenFile(name, flags)
		if err != nil {
			return err
		}
		_, statErr := f.Stat()
		_, writeErr := f.Write([]byte(data))
		return errors.Join(statErr, writeErr, f.Close())
	}
	put := func(name, data string) error { return putAs(create, name, data) }
	get := func(name, want string) error {
		f, err := c.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		var got bytes.Buffer
		if _, err := f.WriteTo(&got); err != nil {
			return err
		}
		if got.String() != want {
			return fmt.Errorf("%d bytes that differ", got.Len())
		}
		return nil
	}
	only := func(_ any, err error) error { return err }

	var s steps
	s.ok("getwd", only(c.Getwd()))
	s.ok("list /", only(c.ReadDir("/")))
	big := strings.Repeat("0123456789abcdef", 6000) // three packets
	for _, mount := range []string{"in", "atomic", "version", "reject", "home"} {
		d := "/" + mount + "/" + dir
		_ = c.RemoveAll(d) // what an earlier session has left
		s.ok("mkdir "+d, c.Mkdir(d))
		s.refused("mkdir again "+d, c.Mkdir(d))
		if mount == "reject" {
			s.refused("over max_file_size "+d, put(d+"/big", big))
			_ = c.Remove(d + "/big")
		} else {
			s.ok("upload "+d, put(d+"/big", big))
			s.ok("download "+d, get(d+"/big", big))
		}
		s.ok("upload a small file "+d, put(d+"/a", "one"))
		if again := put(d+"/a", "two"); mount == "reject" {
			s.refused("replace "+d, again)
		} else {
			s.ok("replace "+d, again)
		}
		s.ok("stat "+d, only(c.Stat(d+"/a")))
		s.ok("lstat "+d, only(c.Lstat(d+"/a")))
		s.ok("chtimes "+d, c.Chtimes(d+"/a", time.Now(), time.Now()))
		s.ok("truncate "+d, func() error {
			f, err := c.OpenFile(d+"/t", create)
			if err != nil {
				return err
			}
			_, writeErr := f.Write([]byte("shorter"))
			if mount == "in" {
				writeErr = errors.Join(writeErr, f.Truncate(5))
			}
			return errors.Join(writeErr, f.Close())
		}())
		s.ok("rename "+d, c.Rename(d+"/a", d+"/b"))
		s.ok("upload again "+d, put(d+"/a", "three"))
		if over := c.PosixRename(d+"/a", d+"/b"); mount == "reject" {
			s.refused("posix-rename "+d, over)
		} else {
			s.ok("posix-rename "+d, over)
		}
		if first := putAs(noTrunc, d+"/b", "four"); mount == "reject" {
			s.refused("upload without truncation "+d, first)
		} else {
			s.ok("upload without truncation "+d, first)
			s.ok("times "+d, c.Chtimes(d+"/b", time.Now(), time.Now()))
			s.ok("rename the upload "+d, c.Rename(d+"/b", d+"/c"))
		}
		s.ok("statvfs "+d, only(c.StatVFS(d)))
		s.refused("symlink "+d, c.Symlink("a", d+"/l"))
		s.ok("remove "+d, c.RemoveAll(d))
	}
	return s.err
}

// resumeUpload breaks off an upload by the end of its session, and resumes it
// in another one.
func resumeUpload(conn *ssh.Client, name string) error {
	c, err := sftp.NewClient(conn)
	if err != nil {
		return err
	}
	_ = c.Remove(name)
	f, err := c.Create(name)
	if err == nil {
		_, err = f.Write([]byte("half, "))
	}
	c.Close() // and not f
	if err != nil {
		return fmt.Errorf("half an upload: %w", err)
	}
	if c, err = sftp.NewClient(conn); err != nil {
		return err
	}
	defer c.Close()
	for { // the first session may still be ending
		if f, err = c.OpenFile(name, os.O_WRONLY|os.O_APPEND); err == nil {
			break
		}
		if !strings.Contains(err.Error(), "file is busy") {
			return fmt.Errorf("resume: %w", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, err = f.WriteAt([]byte("half"), 6)
	return errors.Join(err, f.Close(), c.Remove(name))
}

// useExtensions sends an extension that gosftpd answers itself, and one that
// nobody knows.
func useExtensions(conn *ssh.Client) error {
	s, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	in, _ := s.StdinPipe()
	out, _ := s.StdoutPipe()
	if err := s.RequestSubsystem("sftp"); err != nil {
		return err
	}
	packet := func(kind byte, id uint32, name string) []byte {
		b := binary.BigEndian.AppendUint32([]byte{kind}, id)
		if name != "" {
			b = append(binary.BigEndian.AppendUint32(b, uint32(len(name))), name...)
		}
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
	}
	const (
		initialize, version  = 1, 2 // SSH_FXP_…
		extended, reply, bad = 200, 201, 101
	)
	for _, p := range []struct {
		send   []byte
		answer byte
	}{
		{packet(initialize, 3, ""), version},
		{packet(extended, 1, "limits@openssh.com"), reply},
		{packet(extended, 2, "nobody@example.com"), bad},
	} {
		if _, err := in.Write(p.send); err != nil {
			return err
		}
		head := make([]byte, 5)
		if _, err := io.ReadFull(out, head); err != nil {
			return fmt.Errorf("an extension: %w", err)
		}
		if _, err := io.CopyN(io.Discard, out, int64(binary.BigEndian.Uint32(head))-1); err != nil {
			return err
		}
		if head[4] != p.answer {
			return fmt.Errorf("an extension: the answer is of type %d, not %d", head[4], p.answer)
		}
	}
	return nil
}

// proveHostKey asks for the proof that OpenSSH wants for a new host key.
func (s *usedServer) proveHostKey(conn *ssh.Client) error {
	b, err := os.ReadFile(filepath.Join(s.dir, "state", "host_key"))
	if err != nil {
		return err
	}
	key, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return err
	}
	ok, _, err := conn.SendRequest("hostkeys-prove-00@openssh.com", true, ssh.Marshal(struct{ Key string }{string(key.PublicKey().Marshal())}))
	if err == nil && !ok {
		err = errors.New("refused")
	}
	if err != nil {
		return fmt.Errorf("the proof of a host key: %w", err)
	}
	return nil
}
