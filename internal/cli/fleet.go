package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/internal/peer"
)

func DefaultAddr() string {
	if a := os.Getenv("SANDMAN_ADDR"); a != "" {
		return a
	}
	return "127.0.0.1:" + strconv.Itoa(peer.DefaultPort)
}

func Stats(args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	state := fs.String("state", DefaultState(), StateFlagHelp)
	if HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	clientStats(*state)
}

func Nodes(args []string) {
	fs := flag.NewFlagSet("nodes", flag.ExitOnError)
	state := fs.String("state", DefaultState(), StateFlagHelp)
	addr := fs.String("addr", DefaultAddr(), "control-plane address (default $SANDMAN_ADDR or 127.0.0.1:4242)")
	local := fs.Bool("local", false, "browse mDNS and local registry files instead of asking the daemon")
	asJSON := fs.Bool("json", false, "emit JSON instead of a table")
	if HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	if !*local {
		hosts, err := ClientForAddr(*addr).Hosts()
		if err == nil {
			if *asJSON {
				b, _ := json.MarshalIndent(hosts, "", "  ")
				fmt.Println(string(b))
				return
			}
			rows := make([][]string, 0, len(hosts))
			for _, h := range hosts {
				var gpus []string
				for _, g := range h.Gpus {
					s := fmt.Sprintf("%d %s", g.Index, g.Name)
					if g.Busy {
						s += " (busy)"
					}
					gpus = append(gpus, s)
				}
				rows = append(rows, []string{h.Name, h.Addr, strings.Join(h.Labels, ","), strings.Join(gpus, ", "), h.Seen})
			}
			RenderTable([]string{"NAME", "ADDR", "LABELS", "GPUS", "SEEN"}, rows)
			if len(rows) == 0 {
				fmt.Println("no registered hosts")
				return
			}
			// ADDR is what the control plane dials to place work, not a job
			// endpoint: `run` speaks the job protocol, which the daemon
			// serves on :4242 — a worker's endpoint answers the placement
			// API only, so pointing `run` at it is rejected.
			fmt.Println("\nADDR is where the control plane places work. `sandman run` targets a daemon")
			fmt.Println("(or any host:port speaking the job protocol); work on a worker is placed by a pipeline.")
			return
		}
		// daemon unreachable: fall back to the local mDNS browse
		fmt.Fprintf(os.Stderr, "sandman: daemon not reachable at %s — falling back to local browse\n", *addr)
	}
	clientNodes(*state)
}

func Attach(args []string) {
	fs := flag.NewFlagSet("attach", flag.ExitOnError)
	state := fs.String("state", DefaultState(), StateFlagHelp)
	if HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 2 {
		die("usage: sandman attach <name> <addr>", 2)
	}
	if err := peer.Attach(*state, rest[0], rest[1]); err != nil {
		die("attach: "+err.Error(), 1)
	}
	fmt.Printf("attached %s -> %s\n", rest[0], rest[1])
}

func Detach(args []string) {
	fs := flag.NewFlagSet("detach", flag.ExitOnError)
	state := fs.String("state", DefaultState(), StateFlagHelp)
	if HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 1 {
		die("usage: sandman detach <name>", 2)
	}
	if err := peer.Detach(*state, rest[0]); err != nil {
		die("detach: "+err.Error(), 1)
	}
	fmt.Printf("detached %s\n", rest[0])
}

// clientNodes prints the fleet: registry/peers files merged with a live mDNS
// browse, so it works on any machine, node or not.
func clientNodes(state string) {
	nodes := peer.Fleet(state)
	rows := make([][]string, 0, len(nodes))
	for _, n := range nodes {
		role := n.Role
		if role == "" {
			role = "-"
		}
		ver := n.Version
		if ver == "" {
			ver = "-"
		}
		rows = append(rows, []string{n.Name, n.Addr, n.Docker, role, ver, n.Source})
	}
	RenderTable([]string{"NAME", "ADDR", "DOCKER", "ROLE", "VERSION", "SOURCE"}, rows)
	if len(rows) == 0 {
		fmt.Println("no nodes")
	}
}
func clientStats(state string) {
	for _, ns := range peer.CollectStats(peer.Fleet(state), 10*time.Second) {
		b, err := json.Marshal(ns)
		if err != nil {
			continue
		}
		fmt.Println(string(b))
	}
}
