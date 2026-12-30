package peer

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestBackendHandshakeAndDispatch(t *testing.T) {
	backend := Backend{
		Name: "agent", Version: "v1", DockerVersion: func() string { return "24" },
		Stats: func(w *bufio.Writer) { _ = WriteLine(w, "STATS", "0") },
	}
	for _, tc := range []struct{ name, command, reply string }{
		{"stats", "STATS", "STATS 0\n"},
		{"empty", "", ""},
		{"worker without run support", "RUN", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			input := strings.NewReader("HELLO " + ProtoVersion + "\n" + tc.command + "\n")
			go backend.Serve(server, bufio.NewReader(input))
			got, err := io.ReadAll(client)
			if err != nil {
				t.Fatal(err)
			}
			if want := "OK node=agent docker=24 version=v1\n" + tc.reply; string(got) != want {
				t.Fatalf("reply = %q, want %q", got, want)
			}
		})
	}
}
