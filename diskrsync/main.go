package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/dop251/diskrsync"
	"github.com/dop251/spgz"

	flag "github.com/spf13/pflag"
	"github.com/vbauerster/mpb/v8"
)

const (
	modeSource = iota
	modeTarget
)

type options struct {
	sshFlags   string
	cmdPath    string
	noCompress bool
	verbose    bool
}

// deviceFile is a block or character device: its size cannot be changed.
type deviceFile struct{ spgz.SparseFile }

// CheckSize is called by diskrsync.Target before anything is written.
func (d deviceFile) CheckSize(size int64) error {
	pos, err := d.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	end, err := d.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size > end {
		return fmt.Errorf("target device is too small: %d bytes, source has %d", end, size)
	}
	_, err = d.Seek(pos, io.SeekStart)
	return err
}

// Truncate accepts a device that is larger than the source, leaving the rest as it is.
func (d deviceFile) Truncate(size int64) error {
	return d.CheckSize(size)
}

type proc interface {
	Start(cmdReader io.Reader, cmdWriter io.WriteCloser, errChan chan error, calcPl, syncPl diskrsync.ProgressListener) error
	IsLocal() bool
}

type localProc struct {
	p    string
	mode int
	opts *options
}

type remoteProc struct {
	p    string
	mode int
	opts *options
	host string
	cmd  *exec.Cmd

	stderr     *io.PipeWriter // receives the remote's stderr when it carries progress
	stderrDone chan struct{}  // closed once all of it has been processed
}

// used to prevent output to stderr while the progress bars are active
var bufStderr = bufferedOut{
	w: os.Stderr,
}

func usage() {
	_, _ = fmt.Fprintf(os.Stderr, "Usage: %s [flags] <src> <dst>\nsrc and dst is [[user@]host:]path\n\nFlags:\n", os.Args[0])
	flag.PrintDefaults()
	os.Exit(2)
}

// split separates [[user@]host:]path. As in rsync, a colon after a slash is part of a local path.
func split(arg string) (host, path string) {
	h, p, found := strings.Cut(arg, ":")
	if !found || h == "" || strings.Contains(h, "/") {
		return "", arg
	}
	if p == "" {
		p = "./"
	}
	return h, p
}

// plainPath matches names that no shell treats specially. They are left unquoted, because a remote
// cmd.exe would take the quotes as part of the name.
var plainPath = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)

var tildePrefix = regexp.MustCompile(`^~[A-Za-z0-9._-]*(/|$)`)

// quotePath protects a path from the remote shell, leaving a leading ~/ or ~user/ to be expanded.
func quotePath(p string) string {
	if plainPath.MatchString(p) {
		return p
	}
	prefix := tildePrefix.FindString(p)
	rest := p[len(prefix):]
	if rest == "" && prefix != "" {
		return prefix
	}
	return prefix + "'" + strings.ReplaceAll(rest, "'", `'\''`) + "'"
}

func createProc(arg string, mode int, opts *options) proc {
	host, path := split(arg)
	if host != "" {
		return createRemoteProc(host, path, mode, opts)
	}
	return createLocalProc(path, mode, opts)
}

func createRemoteProc(host, path string, mode int, opts *options) proc {
	return &remoteProc{
		host: host,
		p:    path,
		mode: mode,
		opts: opts,
	}
}

func createLocalProc(p string, mode int, opts *options) proc {
	return &localProc{
		p:    p,
		mode: mode,
		opts: opts,
	}
}

func (p *localProc) Start(cmdReader io.Reader, cmdWriter io.WriteCloser, errChan chan error, calcPl, syncPl diskrsync.ProgressListener) error {
	go p.run(cmdReader, cmdWriter, errChan, calcPl, syncPl)
	return nil
}

func (p *localProc) IsLocal() bool {
	return true
}

func (p *localProc) run(cmdReader io.Reader, cmdWriter io.WriteCloser, errChan chan error, calcPl, syncPl diskrsync.ProgressListener) {
	var err error
	if p.mode == modeSource {
		err = doSource(p.p, cmdReader, cmdWriter, p.opts, calcPl, syncPl)
	} else {
		err = doTarget(p.p, cmdReader, cmdWriter, p.opts, calcPl, syncPl)
	}

	cerr := cmdWriter.Close()
	if err == nil {
		err = cerr
	}
	errChan <- err
}

func (p *remoteProc) pipeCopy(dst io.WriteCloser, src io.Reader) {
	_, err := io.Copy(dst, src)
	if err != nil {
		if !errors.Is(err, io.ErrClosedPipe) {
			log.Printf("pipe copy failed: %v", err)
		}
		// the local side is gone: stop ssh, the remote may otherwise send the rest of the disk
		_ = p.cmd.Process.Kill()
	}
	err = dst.Close()
	if err != nil {
		log.Printf("close failed after pipe copy: %v", err)
	}
}

func (p *remoteProc) Start(cmdReader io.Reader, cmdWriter io.WriteCloser, errChan chan error, calcPl, syncPl diskrsync.ProgressListener) error {
	if strings.HasPrefix(p.host, "-") {
		return fmt.Errorf("invalid host %q", p.host)
	}
	cmd := exec.Command("ssh")
	p.cmd = cmd
	args := cmd.Args

	args = append(args, strings.Fields(p.opts.sshFlags)...)

	// an explicit --cmd-path is left as it is, so that it can be a command such as "sudo diskrsync"
	cmdPath := p.opts.cmdPath
	if cmdPath == "" {
		cmdPath = quotePath(os.Args[0])
	}
	args = append(args, p.host, cmdPath)

	if p.mode == modeSource {
		args = append(args, "--source")
	} else {
		args = append(args, "--target")
		if p.opts.noCompress {
			args = append(args, "--no-compress")
		}
	}
	if p.opts.verbose && calcPl == nil {
		args = append(args, "--verbose")
	}
	if calcPl == nil {
		cmd.Stderr = os.Stderr
	} else {
		stderr, stderrWriter := io.Pipe()
		cmd.Stderr = stderrWriter
		// Wait reads stderr to the end, but a helper of ssh may hold it open forever
		cmd.WaitDelay = 2 * time.Second
		p.stderr = stderrWriter
		args = append(args, "--calc-progress")
		if syncPl != nil {
			args = append(args, "--sync-progress")
		}

		p.stderrDone = make(chan struct{})
		go func() {
			defer close(p.stderrDone)
			r := bufio.NewReader(stderr)
			// whatever way the progress parsing ends, pass the rest through
			defer func() {
				_, _ = io.Copy(&bufStderr, r) // held back while the bars are drawn
				// if stderr cannot be written, ssh must still not block on it
				_, _ = io.Copy(io.Discard, r)
			}()
			readStart := func() (string, error) {
				for {
					line, err := r.ReadString('\n')
					if name := strings.TrimPrefix(line, "[Start "); name != line && len(name) > 1 {
						return name[:len(name)-2], nil
					}
					if len(line) > 0 {
						_, werr := bufStderr.Write([]byte(line))
						if werr != nil {
							return "", werr
						}
					}
					if err != nil {
						return "", err
					}
				}
			}
			pr := &progressReader{
				r:  r,
				w:  &bufStderr,
				pl: calcPl,
			}
			name, err := readStart()
			if err != nil {
				return
			}
			if name == "calc" {
				err := pr.read()
				if err != nil {
					return
				}
				if syncPl != nil {
					name, err = readStart()
					if err != nil {
						return
					}
				}
			}
			if syncPl != nil && name == "sync" {
				pr.pl = syncPl
				err = pr.read()
				if err != nil {
					return
				}
			}
		}()
	}

	// only when needed: sudoers and forced-command rules match the exact command
	if strings.HasPrefix(p.p, "-") {
		args = append(args, "--")
	}
	args = append(args, quotePath(p.p))
	cmd.Args = args
	cmd.Stdin = cmdReader

	r, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	err = cmd.Start()
	if err != nil {
		return err
	}
	go p.run(cmdWriter, r, errChan)
	return nil
}

func (p *remoteProc) IsLocal() bool {
	return false
}

func (p *remoteProc) run(w io.WriteCloser, r io.Reader, errChan chan error) {
	p.pipeCopy(w, r)
	err := p.cmd.Wait()
	if p.stderr != nil {
		_ = p.stderr.Close()
		<-p.stderrDone
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // ssh succeeded, something else kept its pipes open
	}
	errChan <- err
}

func doSource(p string, cmdReader io.Reader, cmdWriter io.WriteCloser, opts *options, calcPl, syncPl diskrsync.ProgressListener) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }() // read-only, nothing to lose

	var src io.ReadSeeker

	// Try to open as an spgz file
	sf, err := spgz.NewFromFile(f, os.O_RDONLY)
	if err != nil {
		if !errors.Is(err, spgz.ErrInvalidFormat) {
			return err
		}
		src = f
	} else {
		src = sf
	}

	size, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}

	_, err = src.Seek(0, io.SeekStart)
	if err != nil {
		return err
	}

	err = diskrsync.Source(src, size, cmdReader, cmdWriter, true, opts.verbose, calcPl, syncPl)
	cerr := cmdWriter.Close()
	if err == nil {
		err = cerr
	}
	return err
}

func doTarget(p string, cmdReader io.Reader, cmdWriter io.WriteCloser, opts *options, calcPl, syncPl diskrsync.ProgressListener) (err error) {
	var w spgz.SparseFile
	useReadBuffer := false

	flags := os.O_RDWR
	if mayCreate(p) {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(p, flags, 0666)
	if err != nil {
		return
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return
	}

	if info.Mode()&(os.ModeDevice|os.ModeCharDevice) != 0 {
		w = deviceFile{spgz.NewSparseFileWithoutHolePunching(f)}
		useReadBuffer = true
	} else if !opts.noCompress {
		sf, err := spgz.NewFromFileSize(f, os.O_RDWR|os.O_CREATE, diskrsync.DefTargetBlockSize)
		if err != nil {
			if !errors.Is(err, spgz.ErrInvalidFormat) {
				if errors.Is(err, spgz.ErrPunchHoleNotSupported) {
					err = fmt.Errorf("target does not support compression. Try with --no-compress option (error was '%v')", err)
				}
				_ = f.Close()
				return err
			}
		} else {
			w = &diskrsync.FixingSpgzFileWrapper{SpgzFile: sf}
		}
	}

	if w == nil {
		w = spgz.NewSparseFileWithFallback(f)
		useReadBuffer = true
	}

	defer func() {
		cerr := w.Close()
		if err == nil {
			err = cerr
		}
	}()

	size, err := w.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}

	_, err = w.Seek(0, io.SeekStart)

	if err != nil {
		return err
	}

	err = diskrsync.Target(w, size, cmdReader, cmdWriter, useReadBuffer, opts.verbose, calcPl, syncPl)
	if err == nil {
		// success must mean the data is on disk; EINVAL means the file cannot be synced
		if err = w.Sync(); errors.Is(err, syscall.EINVAL) {
			err = nil
		}
	}
	cerr := cmdWriter.Close()
	if err == nil {
		err = cerr
	}

	return
}

// rank orders errors by how much they say about the cause: an error that only follows from the
// other side going away, then the exit status of ssh, then anything else.
func rank(err error) int {
	var exit *exec.ExitError
	if _, ok := errors.AsType[*spgz.ErrCorruptCompressedBlock](err); ok {
		return 3 // the cause for certain, although it also wraps io.ErrUnexpectedEOF
	}
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.ErrClosedPipe):
		return 0
	case errors.As(err, &exit):
		return 1
	}
	return 2
}

// rootCause picks the error to report: the first of the highest rank. Two exit statuses say
// nothing about which side was first to fail, so both are named.
func rootCause(first, next error) error {
	if first == nil || rank(next) > rank(first) {
		return next
	}
	if rank(first) == 1 && rank(next) == 1 {
		return fmt.Errorf("%w; %w", first, next)
	}
	return first
}

func doCmd(opts *options) (err error) {
	for _, arg := range flag.Args() {
		if strings.HasPrefix(arg, ":") {
			return fmt.Errorf("empty host in %q; write ./%s for a local file", arg, arg)
		}
	}
	src := createProc(flag.Arg(0), modeSource, opts)

	path := flag.Arg(1)
	if _, p := split(path); strings.HasSuffix(p, "/") {
		_, srcPath := split(flag.Arg(0))
		path += filepath.Base(srcPath)
	}

	dst := createProc(path, modeTarget, opts)

	return transfer(src, dst, opts)
}

// transfer connects src and dst with a pair of pipes and waits for the sync to finish.
func transfer(src, dst proc, opts *options) (err error) {
	srcErrChan := make(chan error, 1)
	dstErrChan := make(chan error, 1)

	srcReader, dstWriter := io.Pipe()
	dstReader, srcWriter := io.Pipe()

	sr := &diskrsync.CountingReader{Reader: srcReader}
	sw := &diskrsync.CountingWriteCloser{WriteCloser: srcWriter}

	var (
		p                 *mpb.Progress
		cancel            func()
		srcCalcPl, syncPl diskrsync.ProgressListener
	)

	if opts.verbose {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		defer func() {
			if cancel != nil {
				cancel()
			}
			bufStderr.Release()
		}()
		p = mpb.NewWithContext(ctx)
		if src.IsLocal() && !dst.IsLocal() {
			syncPl = newSyncProgressBarListener(p)
		}
		srcCalcPl = newCalcProgressBarListener(p, "Source Checksums")
		log.SetOutput(&bufStderr)
	}
	err = src.Start(sr, sw, srcErrChan, srcCalcPl, syncPl)

	if err != nil {
		return fmt.Errorf("could not start source: %w", err)
	}

	var dstCalcPl, dstSyncPl diskrsync.ProgressListener

	if opts.verbose {
		dstCalcPl = newCalcProgressBarListener(p, "Target Checksums")
		if syncPl == nil {
			dstSyncPl = newSyncProgressBarListener(p)
		}
	}
	err = dst.Start(dstReader, dstWriter, dstErrChan, dstCalcPl, dstSyncPl)

	if err != nil {
		return fmt.Errorf("could not start target: %w", err)
	}

	// The other side may run for hours more, so show a cause as soon as it is known.
	report := func(e error) {
		msg := fmt.Sprintf("%v (waiting for the other side to finish)\n", e)
		if p != nil {
			_, _ = p.Write([]byte(msg)) // above the progress bars
		} else {
			log.Print(msg)
		}
	}

	// Wait for both sides: the target still has to flush when the source fails. A finished side
	// no longer reads, so close its pipe to unblock the other one.
	for srcErrChan != nil || dstErrChan != nil {
		select {
		case dstErr := <-dstErrChan:
			_ = dstReader.Close()
			dstErrChan = nil
			if dstErr != nil {
				dstErr = fmt.Errorf("target error: %w", dstErr)
				err = rootCause(err, dstErr)
				if srcErrChan != nil && rank(dstErr) > 1 {
					report(dstErr)
					// a remote source has nothing to flush
					if remote, ok := src.(*remoteProc); ok && dst.IsLocal() {
						_ = remote.cmd.Process.Kill()
					}
				}
			}
		case srcErr := <-srcErrChan:
			_ = srcReader.Close()
			srcErrChan = nil
			if srcErr != nil {
				srcErr = fmt.Errorf("source error: %w", srcErr)
				err = rootCause(err, srcErr)
				if dstErrChan != nil && rank(srcErr) > 1 {
					report(srcErr)
				}
			}
		}
	}

	if cancel != nil {
		if err == nil {
			p.Wait()
		}
		cancel()
		cancel = nil
	}

	if opts.verbose {
		log.Printf("Read: %d, wrote: %d\n", sr.Count(), sw.Count())
	}
	return
}

// version is the release tag or the Git revision that the Go toolchain stamped into the binary.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "unknown"
}

func main() {
	// These flags are for the remote command mode, not to be used directly.
	var sourceMode = flag.Bool("source", false, "Source mode")
	var targetMode = flag.Bool("target", false, "Target mode")
	var calcProgress = flag.Bool("calc-progress", false, "Write calc progress")
	var syncProgress = flag.Bool("sync-progress", false, "Write sync progress")
	flag.CommandLine.VisitAll(func(f *flag.Flag) {
		f.Hidden = true
	})

	var opts options

	flag.StringVar(&opts.sshFlags, "ssh-flags", "", "SSH flags")
	flag.StringVar(&opts.cmdPath, "cmd-path", "", "Remote command path (defaults to argv[0])")
	flag.BoolVar(&opts.noCompress, "no-compress", false, "Store target as a raw file")
	flag.BoolVar(&opts.verbose, "verbose", false, "Print statistics, progress, and some debug info")

	var showVersion = flag.Bool("version", false, "Print the version and exit")

	flag.Parse()

	if *showVersion {
		fmt.Println("diskrsync", version())
		return
	}

	if *sourceMode || *targetMode {
		var calcPl, syncPl diskrsync.ProgressListener

		if *calcProgress {
			calcPl = &progressWriter{
				name: "calc",
				w:    os.Stderr,
			}
		}

		if *syncProgress {
			syncPl = &progressWriter{
				name: "sync",
				w:    os.Stderr,
			}
		}

		if *sourceMode {
			err := doSource(flag.Arg(0), os.Stdin, os.Stdout, &opts, calcPl, syncPl)
			if err != nil {
				log.Fatalf("Source failed: %s", err.Error())
			}
		} else {
			err := doTarget(flag.Arg(0), os.Stdin, os.Stdout, &opts, calcPl, syncPl)
			if err != nil {
				log.Fatalf("Target failed: %s", err.Error())
			}
		}
	} else {
		if flag.NArg() != 2 || flag.Arg(0) == "" || flag.Arg(1) == "" {
			usage()
		}
		err := doCmd(&opts)
		if err != nil {
			log.Fatal(err)
		}
	}

}

// mayCreate reports whether a missing target may be created. A new file under /dev is a mistyped
// or inactive device: the backup would go to RAM.
func mayCreate(path string) bool {
	abs, err := filepath.Abs(path)
	return err != nil || !strings.HasPrefix(abs, "/dev/") || strings.HasPrefix(abs, "/dev/shm/")
}
