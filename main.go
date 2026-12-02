// Command wa-router turns one domain into many WhatsApp rotation links.
// Each site gets its own path, such as /web1, with its own WhatsApp numbers
// and preset message, and one admin panel manages every site.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // the timezone setting works on servers without zoneinfo files
)

// version is set by build.sh: -ldflags "-X main.version=1.0.0".
var version = "dev"

// options are the command-line flags of the server.
type options struct {
	addr             string
	dataDir          string
	limitIP          int
	limitTotal       int
	allowUnprotected bool
	dev              bool
	flushEvery       time.Duration // click writer interval; zero means one second
}

// app is the running program: the configuration snapshot, the in-memory
// rotation and limit state, and the two databases.
type app struct {
	opts       options
	dir        string // absolute path of the data directory
	lock       *os.File
	store      *store
	snap       atomic.Pointer[snapshot]
	saveMu     sync.Mutex // serializes admin saves with the snapshot rebuild after each
	rot        *rotator
	limits     *clickLimiter
	logins     *loginLimiter
	writer     *clickWriter
	jobs       jobStatus
	setupToken string // plaintext setup token while setup is pending, for the startup log
	started    time.Time
	now        func() time.Time
	closeOnce  sync.Once
}

var errAlreadyRunning = errors.New("another wa-router process is already using this data directory")

func main() {
	log.SetOutput(os.Stdout)
	log.SetFlags(log.LstdFlags)
	if len(os.Args) > 1 && os.Args[1] == "reset-admin" {
		os.Exit(resetAdminCommand(os.Args[2:]))
	}
	os.Exit(serveCommand(os.Args[1:]))
}

func serveCommand(args []string) int {
	fl := flag.NewFlagSet("wa-router", flag.ContinueOnError)
	fl.SetOutput(os.Stdout)
	var o options
	var showVersion bool
	fl.StringVar(&o.addr, "addr", "127.0.0.1:8090", "listen address")
	fl.StringVar(&o.dataDir, "data", "./data", "data directory")
	fl.IntVar(&o.limitIP, "limit-ip", 200, "counted clicks per IP (IPv6: per /64) per 10 minutes")
	fl.IntVar(&o.limitTotal, "limit-total", 30000, "counted clicks across the system per 10 minutes")
	fl.BoolVar(&o.allowUnprotected, "allow-unprotected", false, "ignore origin protection until restarted without this flag")
	fl.BoolVar(&o.dev, "dev", false, "local testing only: cookies without Secure, origin check off")
	fl.BoolVar(&showVersion, "version", false, "print the version and exit")
	fl.Usage = func() {
		fmt.Fprint(fl.Output(), "Usage:\n  wa-router [flags]\n  wa-router reset-admin -data <dir>\n\nFlags:\n")
		fl.PrintDefaults()
	}
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if showVersion {
		fmt.Println("wa-router", version)
		return 0
	}
	if fl.NArg() > 0 {
		fmt.Printf("unexpected argument %q\n", fl.Arg(0))
		fl.Usage()
		return 2
	}
	if o.limitIP < 1 || o.limitTotal < 1 {
		fmt.Println("-limit-ip and -limit-total must be at least 1")
		return 2
	}

	a, err := openApp(o)
	if err != nil {
		log.Printf("startup failed: %v", err)
		return 1
	}
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		log.Printf("startup failed: %v", err)
		a.close()
		return 1
	}
	srv := &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	jobsCtx, stopJobs := context.WithCancel(context.Background())
	go a.runJobs(jobsCtx)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	a.logStartup()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	code := 0
	select {
	case s := <-sig:
		log.Printf("received %v, shutting down", s)
	case err := <-serveErr:
		log.Printf("server stopped: %v", err)
		code = 1
	}
	// Stop accepting requests and let those in flight finish, then write every
	// queued click; the whole sequence stays within 10 seconds.
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	cancel()
	stopJobs()
	a.close()
	log.Print("stopped")
	return code
}

// openApp prepares the data directory, opens both databases, completes the
// settings on first start and starts the click writer.
func openApp(o options) (*app, error) {
	dir, err := filepath.Abs(o.dataDir)
	if err != nil {
		return nil, err
	}
	if err := prepareDataDir(dir); err != nil {
		return nil, err
	}
	lock, err := lockDataDir(dir)
	if err != nil {
		return nil, err
	}
	st, err := openStore(dir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	a := &app{
		opts:    o,
		dir:     dir,
		lock:    lock,
		store:   st,
		rot:     newRotator(),
		limits:  newClickLimiter(o.limitIP, o.limitTotal),
		logins:  newLoginLimiter(),
		started: time.Now(),
		now:     time.Now,
	}
	ctx := context.Background()
	err = initSettings(ctx, st)
	if err == nil {
		err = a.reload(ctx)
	}
	if err == nil {
		err = a.snap.Load().validate()
	}
	if err == nil && a.snap.Load().passwordHash == "" {
		a.setupToken, err = a.ensureSetupToken(ctx)
	}
	if err != nil {
		st.close()
		lock.Close()
		return nil, fmt.Errorf("main.db: %w", err)
	}
	if st.clicksErr != nil {
		log.Printf("click log unavailable, links keep working and statistics are still recorded: %v", st.clicksErr)
	}
	a.writer = newClickWriter(st, o.flushEvery)
	go a.writer.run()
	return a, nil
}

// close writes the queued clicks, closes both databases and releases the
// data directory lock.
func (a *app) close() {
	a.closeOnce.Do(func() {
		if a.writer != nil {
			a.writer.stop()
		}
		a.store.close()
		a.lock.Close()
	})
}

// reload rebuilds the configuration snapshot from main.db and swaps it in;
// requests in flight keep the snapshot they started with.
func (a *app) reload(ctx context.Context) error {
	settings, err := a.store.loadSettings(ctx)
	if err != nil {
		return err
	}
	sites, err := a.store.liveSites(ctx)
	if err != nil {
		return err
	}
	a.snap.Store(newSnapshot(settings, sites))
	return nil
}

func (a *app) logStartup() {
	s := a.snap.Load()
	log.Printf("wa-router %s listening on %s, data directory %s", version, a.opts.addr, a.dir)
	if a.opts.dev {
		log.Print("development mode: cookies are sent without Secure and origin protection is off; never use -dev in production")
	}
	if a.opts.allowUnprotected {
		log.Print("-allow-unprotected is set: origin protection is ignored until the program is restarted without it")
	}
	if a.setupToken != "" {
		// Printed without the log prefix so each line starts with its label.
		fmt.Print(setupText(s.adminPath, a.setupToken, a.dir))
	}
}

// ServeHTTP routes every request: local health checks, origin protection,
// the admin panel under its secret path, and site links for everything else.
func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			log.Printf("panic serving %s %s: %v\n%s", r.Method, r.URL.Path, v, debug.Stack())
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
	}()
	s := a.snap.Load()
	path := r.URL.Path
	// A local health check reaches the program directly. Requests the web
	// server forwards also come from loopback, but they carry its proxy
	// headers and pass origin protection like any other.
	if path == "/healthz" && isLoopback(r.RemoteAddr) &&
		r.Header.Get("X-Real-IP") == "" && r.Header.Get("X-Forwarded-For") == "" {
		serveHealth(w)
		return
	}
	trusted := s.originSecret != "" &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Origin-Auth")), []byte(s.originSecret)) == 1
	if s.originRequired && !trusted && !a.opts.allowUnprotected && !a.opts.dev {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	switch {
	case path == "/healthz":
		serveHealth(w)
	case path == s.adminPath || strings.HasPrefix(path, s.adminPath+"/"):
		a.serveAdmin(w, r, s, trusted)
	default:
		a.serveLink(w, r, s, trusted)
	}
}

func serveHealth(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, "ok")
}

func isLoopback(remoteAddr string) bool {
	ap, err := netip.ParseAddrPort(remoteAddr)
	return err == nil && ap.Addr().IsLoopback()
}

// prepareDataDir creates the data directory when it is missing and refuses
// one that belongs to another user, so that a command run as root cannot
// leave files the service user is unable to write.
func prepareDataDir(dir string) error {
	if strings.ContainsAny(dir, "?#") {
		return fmt.Errorf("data directory %s: the path must not contain ? or #", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, p := range []string{dir, filepath.Join(dir, "main.db"), filepath.Join(dir, "clicks.db")} {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) == os.Geteuid() {
			continue
		}
		owner := userName(int(st.Uid))
		return fmt.Errorf("%s belongs to user %s, but wa-router runs as user %s; run it as the owner instead: sudo -u %s %s",
			p, owner, userName(os.Geteuid()), owner, commandLine())
	}
	return nil
}

// lockDataDir takes an exclusive lock on data/.lock; a second process on the
// same data directory gets errAlreadyRunning.
func lockDataDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errAlreadyRunning
		}
		return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
	}
	return f, nil
}

func userName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		return u.Username
	}
	return strconv.Itoa(uid)
}

// commandLine is the current command, quoted for a shell.
func commandLine() string {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	parts := []string{shellQuote(exe)}
	for _, arg := range os.Args[1:] {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@,+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// resetAdminCommand implements "wa-router reset-admin -data <dir>": it clears
// the password, signs every session out and prints a new setup token.
func resetAdminCommand(args []string) int {
	fl := flag.NewFlagSet("wa-router reset-admin", flag.ContinueOnError)
	fl.SetOutput(os.Stdout)
	dataDir := fl.String("data", "./data", "data directory")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if _, err := os.Stat(filepath.Join(dir, "main.db")); err != nil {
		fmt.Printf("no wa-router data found in %s\n", dir)
		return 1
	}
	if err := prepareDataDir(dir); err != nil {
		fmt.Println(err)
		return 1
	}
	lock, err := lockDataDir(dir)
	if errors.Is(err, errAlreadyRunning) {
		fmt.Println("wa-router is running with this data directory. Stop the project, run reset-admin again, then start the project.")
		return 1
	}
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer lock.Close()
	st, err := openStore(dir)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer st.close()
	ctx := context.Background()
	adminPath, token, err := resetAdmin(ctx, st, dir)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println("The admin password is cleared and every admin session is signed out.")
	fmt.Print(setupText(adminPath, token, dir))
	return 0
}
