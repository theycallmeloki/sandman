package cli

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sandman/internal/peer"
)

// RunPeer streams a job from the local process table to a remote node:
// stdin in, stdout/stderr out, signals across, the container's exit code
// back. `sandman run` should feel like ssh: output appears as it happens.
func RunPeer(jobID, node, state, image string, env, argv []string) {
	addr := peer.Resolve(node, state)
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		die(fmt.Sprintf("%s: %v", node, err), 1)
	}
	// every terminal path below exits the process (die/os.Exit), so a
	// defer would never run; the EXIT path closes the connection itself
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)

	if err := peer.WriteLine(w, "HELLO", peer.ProtoVersion); err != nil {
		die("connect: "+err.Error(), 1)
	}
	ok, err := peer.ReadLine(r)
	if err != nil || len(ok) == 0 || ok[0] != "OK" {
		die("handshake failed", 1)
	}

	if err := peer.WriteLine(w, "RUN"); err != nil {
		die("send: "+err.Error(), 1)
	}
	_ = peer.WriteLine(w, jobID)
	_ = peer.WriteLine(w, image)
	for _, e := range env {
		_ = peer.WriteLine(w, "ENV", e)
	}
	_ = peer.WriteLine(w, "CMD")
	for _, a := range argv {
		_ = peer.WriteLine(w, a)
	}
	_ = peer.WriteLine(w, "")

	run, err := peer.ReadLine(r)
	if err != nil || len(run) == 0 || run[0] != "RUNNING" {
		if len(run) > 1 && run[0] == "ERR" {
			die("node rejected job: "+strings.Join(run[1:], " "), 1)
		}
		if len(run) == 0 {
			// A node that answers the greeting and then closes without a
			// verdict is an execution host's exec endpoint: a worker takes
			// work only from the control plane (POST /exec with a full
			// request), so a bare RUN is dropped rather than refused.
			die(fmt.Sprintf("%s completed the handshake, then closed the connection — that address is an execution host's exec endpoint (placed work only), not a job endpoint.\n"+
				"  run against a daemon:  sandman run <daemon> -- <image> <cmd...>\n"+
				"  or let a pipeline place the work on this host:  pipeline --placement <its label>", node), 1)
		}
		die("node rejected job", 1)
	}

	// Forward local signals as remote docker kill signals. The second
	// Ctrl-C escalates to SIGKILL, like any self-respecting terminal.
	signaled := map[string]bool{}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	go func() {
		for s := range sigCh {
			name := "KILL"
			switch s {
			case syscall.SIGINT:
				name = "INT"
			case syscall.SIGTERM:
				name = "TERM"
			case syscall.SIGQUIT:
				name = "QUIT"
			}
			if signaled[name] {
				name = "KILL"
			}
			signaled[name] = true
			_ = peer.WriteLine(w, "SIGNAL", name)
		}
	}()

	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				_ = peer.WriteFrame(w, "DATA", buf[:n])
			}
			if err != nil {
				_ = peer.WriteLine(w, "EOF")
				return
			}
		}
	}()

	for {
		tag, fd, payload, err := peer.ReadEvent(r)
		if err != nil {
			die(fmt.Sprintf("%s: connection lost", node), 1)
		}
		switch tag {
		case "OUT":
			if fd == "1" {
				os.Stderr.Write([]byte(payload))
			} else {
				os.Stdout.Write([]byte(payload))
			}
		case "EXIT":
			code, _ := strconv.Atoi(payload)
			conn.Close()
			os.Exit(code)
		case "ERR":
			die(payload, 1)
		}
	}
}
