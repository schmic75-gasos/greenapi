package main

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// front drží naslouchající soket a předává ho potomkům. Nová verze se spustí vedle staré a začne přijímat
// spojení, až když má všechno načtené. Stará zatím obsluhuje dotazy, jen přestane zapisovat změny.
type child struct {
	cmd  *exec.Cmd
	msg  chan string
	dead chan struct{}
}

func spawn(ln *os.File, data string, handover bool) (*child, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c := &child{cmd: exec.Command(binPath(), "serve", data), msg: make(chan string, 8), dead: make(chan struct{})}
	c.cmd.ExtraFiles = []*os.File{ln, w}
	c.cmd.Stdout, c.cmd.Stderr = os.Stdout, os.Stderr
	c.cmd.Env = append(os.Environ(), "FRONT=1")
	if handover {
		c.cmd.Env = append(c.cmd.Env, "HANDOVER=1")
	}
	if err = c.cmd.Start(); err != nil {
		w.Close()
		r.Close()
		return nil, err
	}
	w.Close()
	go func() {
		for sc := bufio.NewScanner(r); sc.Scan(); {
			c.msg <- sc.Text()
		}
		r.Close()
	}()
	go func() { c.cmd.Wait(); close(c.dead) }()
	return c, nil
}
func binPath() string {
	if v := os.Getenv("GREEN_BIN"); v != "" {
		return v
	}
	return os.Args[0]
}

var errTerm = errors.New("končím")

func (c *child) expect(want string, d time.Duration, term chan os.Signal) error {
	t := time.After(d)
	for {
		select {
		case m := <-c.msg:
			if m == want {
				return nil
			}
		case <-c.dead:
			return fmt.Errorf("proces skončil dřív, než ohlásil „%s“", want)
		case <-term:
			return errTerm
		case <-t:
			return fmt.Errorf("proces neohlásil „%s“ do %s", want, d)
		}
	}
}
func (c *child) stop(d time.Duration) {
	c.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.dead:
	case <-time.After(d):
		c.cmd.Process.Kill()
		<-c.dead
	}
}
func front(data, addr string) {
	l, err := net.Listen("tcp", addr)
	must(err)
	ln, err := l.(*net.TCPListener).File()
	must(err)
	hup, term := make(chan os.Signal, 1), make(chan os.Signal, 2)
	signal.Notify(hup, syscall.SIGHUP)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGINT)
	cur, err := spawn(ln, data, false)
	must(err)
	for {
		select {
		case <-cur.dead:
			log.Print("server skončil, spouštím ho znovu")
			time.Sleep(2 * time.Second)
			if cur, err = spawn(ln, data, false); err != nil {
				log.Fatal(err)
			}
		case <-term:
			cur.stop(8 * time.Second) // Docker po deseti sekundách proces ukončí sám
			return
		case <-hup:
			log.Print("výměna verze: stará přestává zapisovat")
			cur.cmd.Process.Signal(syscall.SIGUSR1)
			if err := cur.expect("paused", 10*time.Minute, term); err != nil {
				if err == errTerm {
					cur.stop(8 * time.Second)
					return
				}
				log.Printf("výměna zrušena: %v", err)
				cur.cmd.Process.Signal(syscall.SIGUSR2)
				continue
			}
			next, err := spawn(ln, data, true)
			if err == nil {
				if err = next.expect("ready", 15*time.Minute, term); err != nil {
					next.cmd.Process.Kill()
					<-next.dead
				}
			}
			if err == errTerm {
				cur.stop(8 * time.Second)
				return
			}
			if err != nil {
				log.Printf("nová verze se nerozběhla, dál běží stará: %v", err)
				cur.cmd.Process.Signal(syscall.SIGUSR2)
				continue
			}
			old := cur
			cur = next
			old.stop(40 * time.Second)
			log.Print("výměna verze hotová")
		}
	}
}

// Roura k rodiči se musí držet v proměnné, jinak ji úklid paměti zavře.
var toFront = func() *os.File {
	if os.Getenv("FRONT") == "" {
		return nil
	}
	return os.NewFile(4, "front")
}()

// tell pošle zprávu rodiči. Bez rodiče nedělá nic.
func tell(m string) {
	if toFront != nil {
		if _, err := fmt.Fprintln(toFront, strings.TrimSpace(m)); err != nil {
			log.Printf("rodič neodpovídá: %v", err)
		}
	}
}
func listen(addr string) (net.Listener, error) {
	if os.Getenv("FRONT") != "" {
		return net.FileListener(os.NewFile(3, "listener"))
	}
	return net.Listen("tcp", addr)
}

// pause počká na dokončení rozdělané dávky i slučování, uloží stav a přestane zapisovat.
func (s *Store) pause() {
	s.paused.Store(true)
	s.followMu.Lock()
	s.followMu.Unlock()
	for s.compacting.Load() {
		time.Sleep(100 * time.Millisecond)
	}
	s.snapshot()
}
