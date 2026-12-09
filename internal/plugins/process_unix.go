//go:build unix

package plugins

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// process is one run of a launched plugin.
type process struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{} // closed once the plugin ended, its group was killed and its output read

	mu      sync.Mutex
	waitErr error
	reaped  bool // the plugin was waited for: its process ID may be reused, signal it no more
}

func (p *process) err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

// outputDrain is how long the last output of an ended plugin is read. A process that left the
// plugin's process group (setsid) may keep the pipes open for ever.
const outputDrain = 2 * time.Second

// spawn starts a plugin in its own process group, optionally as another user. Its stdin stays
// open while PayMesh runs: a plugin should exit when it reads end-of-file there (PayMesh died).
// When the plugin ends, what is left of its process group is killed.
func spawn(cfg Plugin, env []string, dir string, output func(stream string, r io.Reader)) (*process, error) {
	cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...) //nolint:gosec // G204: the operator's plugins file names the program
	cmd.Env = env
	cmd.Dir = cfg.Dir
	if cmd.Dir == "" {
		cmd.Dir = dir
	}
	attr := &syscall.SysProcAttr{Setpgid: true}
	if cfg.User != "" {
		u, err := user.Lookup(cfg.User)
		if err != nil {
			return nil, err
		}
		uid, _ := strconv.ParseUint(u.Uid, 10, 32)
		gid, _ := strconv.ParseUint(u.Gid, 10, 32)
		if cfg.Group != "" {
			g, err := user.LookupGroup(cfg.Group)
			if err != nil {
				return nil, err
			}
			gid, _ = strconv.ParseUint(g.Gid, 10, 32)
		}
		attr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), NoSetGroups: true}
		// The plugin creates its socket in its own directory.
		if err := os.Chown(dir, int(uid), int(gid)); err != nil {
			return nil, fmt.Errorf("giving the plugin directory to %s: %w (PayMesh must run as root to use user)", cfg.User, err)
		}
	}
	cmd.SysProcAttr = attr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Pipes of our own, not StdoutPipe: Wait then returns when the plugin ends, even while a
	// process it started still holds them.
	var pipes [4]*os.File // stdout r, w, stderr r, w
	closeAll := func() {
		for _, f := range pipes {
			if f != nil {
				_ = f.Close()
			}
		}
	}
	if pipes[0], pipes[1], err = os.Pipe(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if pipes[2], pipes[3], err = os.Pipe(); err != nil {
		_ = stdin.Close()
		closeAll()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = pipes[1], pipes[3]
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		closeAll()
		return nil, err
	}
	_ = pipes[1].Close() // the plugin has them
	_ = pipes[3].Close()
	stdout, stderr := pipes[0], pipes[2]
	p := &process{cmd: cmd, stdin: stdin, done: make(chan struct{})}
	read := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); output("stdout", stdout) }()
	go func() { defer wg.Done(); output("stderr", stderr) }()
	go func() { wg.Wait(); close(read) }()
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.reaped = true
		p.waitErr = err
		if err == nil {
			p.waitErr = errors.New("exit status 0")
		}
		// What the plugin started goes with it. A process group cannot be reused while it has a
		// member, so this reaches only the plugin's own processes.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		p.mu.Unlock()
		select {
		case <-read:
		case <-time.After(outputDrain):
			_ = stdout.Close() // unblocks the readers
			_ = stderr.Close()
			<-read
		}
		_ = stdout.Close()
		_ = stderr.Close()
		close(p.done)
	}()
	return p, nil
}

// stopGrace is how long a plugin has to exit after SIGTERM before it is killed.
const stopGrace = 5 * time.Second

// stop ends the plugin's process group: SIGTERM, then SIGKILL after stopGrace.
func (p *process) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.stdin.Close()
	p.signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(stopGrace):
		p.signal(syscall.SIGKILL)
		<-p.done
	}
}

// signal signals the plugin's process group, unless the plugin was already waited for.
func (p *process) signal(sig syscall.Signal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaped {
		_ = syscall.Kill(-p.cmd.Process.Pid, sig)
	}
}

func canDial(socket string) bool {
	c, err := net.DialTimeout("unix", socket, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}
