package execution

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func execJSONTestRequests() []ExecRequest {
	large := bytes.Repeat([]byte("0123456789abcdef"), 5000) // 80 KiB
	return []ExecRequest{
		{},
		{
			JobID:             "job-1",
			Index:             2,
			Attempt:           3,
			Cname:             "cname",
			Image:             "alpine:3",
			Cmd:               []string{"sh", "-c", "echo <hi> & bye"},
			Stdin:             []string{"in"},
			ErrCmd:            []string{"true"},
			ErrStdin:          []string{"err"},
			Env:               []string{"A=1", "B=<&>\n\"'", "UNICODE=✓"},
			Sides:             []ExecSide{{Name: "in", Files: []ShipFile{{Path: "a/b.txt", Data: []byte("hello\x00world"), Digest: strings.Repeat("a", 64), Size: 11}, {Path: "empty.txt"}}}},
			Volumes:           []ExecVolume{{Name: "v", HostPath: "/tmp/x"}, {Name: "e", EmptyDir: true}},
			Memory:            "128m",
			MemoryReservation: "64m",
			CPU:               1.5,
			DatumTimeout:      "10s",
			AcceptReturnCode:  42,
			User:              "nobody",
			Workdir:           "/work",
			Gpus:              []int{0, 2},
			Stream:            true,
		},
		{
			JobID: "job-nil-slices",
			Cname: "c",
			Env:   nil,
			Sides: nil,
		},
		{
			JobID: "job-empty-slices",
			Cname: "c",
			Env:   []string{},
			Sides: []ExecSide{},
		},
		{
			JobID: "job-large",
			Cname: "c",
			Env:   []string{},
			Sides: []ExecSide{{
				Name: "in",
				Files: []ShipFile{{
					Path: "big.bin",
					Data: large,
				}, {
					Path:  "parts.txt",
					Parts: []ShipPart{{Digest: strings.Repeat("b", 64), Size: 123}, {Digest: strings.Repeat("c", 64)}},
				}},
			}},
		},
	}
}

func TestWriteRequestJSONMatchesMarshal(t *testing.T) {
	for i, req := range execJSONTestRequests() {
		want, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("case %d: json.Marshal: %v", i, err)
		}
		var got bytes.Buffer
		if err := WriteRequestJSON(&got, req); err != nil {
			t.Fatalf("case %d: WriteRequestJSON: %v", i, err)
		}
		if got.String() != string(want) {
			t.Fatalf("case %d: streamed JSON differs from json.Marshal\n got: %s\nwant: %s", i, got.String(), want)
		}
		var decoded ExecRequest
		if err := json.Unmarshal(got.Bytes(), &decoded); err != nil {
			t.Fatalf("case %d: streamed JSON does not decode: %v", i, err)
		}
	}
}

func TestNewRequestBodyStreamsAndVerifiesLargePayload(t *testing.T) {
	large := bytes.Repeat([]byte("abcdefgh"), (InlineStreamThreshold/8)+1024)
	req := ExecRequest{
		JobID: "stream-body",
		Cname: "c",
		Sides: []ExecSide{{Name: "in", Files: []ShipFile{{Path: "big.bin", Data: large}}}},
	}
	body, finish, err := NewRequestBody(req)
	if err != nil {
		t.Fatalf("NewRequestBody: %v", err)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	want, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("streamed body differs from json.Marshal (%d vs %d bytes)", len(raw), len(want))
	}
	var decoded ExecRequest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Sides) != 1 || len(decoded.Sides[0].Files) != 1 || !bytes.Equal(decoded.Sides[0].Files[0].Data, large) {
		t.Fatal("decoded streamed payload does not match input")
	}
}

func TestNewRequestBodyFinishUnblocksAbortedStream(t *testing.T) {
	large := bytes.Repeat([]byte("x"), InlineStreamThreshold+4096)
	req := ExecRequest{
		JobID: "aborted",
		Cname: "c",
		Sides: []ExecSide{{Name: "in", Files: []ShipFile{{Path: "big.bin", Data: large}}}},
	}
	body, finish, err := NewRequestBody(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := finish(); !StreamedRequestError(err) {
		t.Fatalf("finish after abort error = %v, want pipe-closed or nil", err)
	}
}

func TestSmallRequestUsesMarshalBody(t *testing.T) {
	req := ExecRequest{JobID: "small", Cname: "c", Sides: []ExecSide{}}
	body, finish, err := NewRequestBody(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("small body = %s, want %s", raw, want)
	}
}
