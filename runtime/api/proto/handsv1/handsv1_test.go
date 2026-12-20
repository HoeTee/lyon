package handsv1

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestTunnelMutationFields(t *testing.T) {
	schema, err := os.ReadFile("tunnel.proto")
	if err != nil {
		t.Fatal(err)
	}
	proto := strings.Join(strings.Fields(string(schema)), " ")
	for _, tc := range []struct {
		message, declaration, wire string
		frame                      HostFrame
	}{
		{"HostFrame", "string action_sha = 20;", `"action_sha":"sha"`, HostFrame{ActionSHA: "sha"}},
		{"FsRequest", "DELETE = 6;", `"op":"DELETE"`, HostFrame{Fs: &FsRequest{Op: FsOpDelete}}},
		{"FsRequest", "bool refuse_unread = 10;", `"refuse_unread":true`, HostFrame{Fs: &FsRequest{RefuseUnread: true}}},
		{"ExecRequest", "bytes stdin_data = 11;", `"stdin_data":"YWJj"`, HostFrame{Exec: &ExecRequest{StdinData: []byte("abc")}}},
	} {
		_, rest, _ := strings.Cut(proto, "message "+tc.message+" {")
		body, _, _ := strings.Cut(rest, "message ")
		if !strings.Contains(body, tc.declaration) {
			t.Errorf("%s missing %s", tc.message, tc.declaration)
		}
		data, err := (jsonCodec{}).Marshal(tc.frame)
		if err != nil || !strings.Contains(string(data), tc.wire) {
			t.Errorf("expected %s in %s: %v", tc.wire, data, err)
		}
	}
}

type echoTunnelServer struct{}

func (echoTunnelServer) Connect(stream WorkspaceTunnelConnectServer) error {
	df, err := stream.Recv()
	if err != nil {
		return err
	}
	return stream.Send(&HostFrame{
		ReqID:      df.ReqID,
		StepID:     "st_echo",
		LeaseEpoch: 7,
		Ping:       &Ping{UnixMs: 12345},
	})
}

func TestWorkspaceTunnelRoundtrip(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()

	srv := grpc.NewServer(ServerOptionForceCodec())
	RegisterWorkspaceTunnelServer(srv, echoTunnelServer{})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	cc, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer cc.Close()

	client := NewWorkspaceTunnelClient(cc)
	stream, err := client.Connect(context.Background())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := stream.Send(&DaemonFrame{
		ReqID: 99,
		Hello: &Hello{WorkspaceID: "ws_1", Mode: "LOCAL"},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	hf, err := stream.Recv()
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	if hf.ReqID != 99 || hf.LeaseEpoch != 7 || hf.Ping == nil || hf.Ping.UnixMs != 12345 {
		t.Fatalf("unexpected frame: %+v", hf)
	}
}
