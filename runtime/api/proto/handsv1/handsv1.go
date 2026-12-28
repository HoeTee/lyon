package handsv1

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/status"
)

const (
	// CodecName uses gRPC JSON framing over HTTP/2 so handsv1 works without
	// requiring external protoc codegen while remaining wire-compatible with tunnel.proto.
	CodecName = "lyon-json"

	PriorityControl uint32 = 0
	PriorityNormal  uint32 = 1
)

type jsonCodec struct{}

func (jsonCodec) Marshal(v any) ([]byte, error) {
	if f, ok := v.(*DesktopFrame); ok {
		return f.marshalWire(), nil
	}
	return json.Marshal(v)
}
func (jsonCodec) Unmarshal(b []byte, v any) error {
	if f, ok := v.(*DesktopFrame); ok {
		return f.unmarshalWire(b)
	}
	return json.Unmarshal(b, v)
}
func (jsonCodec) Name() string { return CodecName }

func init() {
	encoding.RegisterCodec(jsonCodec{})
}

// CallOptionForceCodec ensures gRPC clients use the handsv1 codec.
func CallOptionForceCodec() grpc.CallOption {
	return grpc.CallContentSubtype(CodecName)
}

// ServerOptionForceCodec registers the handsv1 codec on a gRPC server.
func ServerOptionForceCodec() grpc.ServerOption {
	return grpc.ForceServerCodec(jsonCodec{})
}

// HostFrame is sent from Control Plane / Brain to ws-daemon.
type HostFrame struct {
	Desktop        *DesktopReq        `json:"desktop,omitempty"`
	ReqID          uint64             `json:"req_id,omitempty"`
	StepID         string             `json:"step_id,omitempty"`
	Priority       uint32             `json:"priority,omitempty"`
	ThreadID       string             `json:"thread_id,omitempty"`
	LeaseEpoch     int64              `json:"lease_epoch,omitempty"`
	WorktreeID     string             `json:"worktree_id,omitempty"`
	ReadOnly       bool               `json:"read_only,omitempty"`
	WorkspaceID    string             `json:"workspace_id,omitempty"`
	ApprovalID     string             `json:"approval_id,omitempty"`
	ActionSHA      string             `json:"action_sha,omitempty"`
	Ping           *Ping              `json:"ping,omitempty"`
	Fs             *FsRequest         `json:"fs,omitempty"`
	Exec           *ExecRequest       `json:"exec,omitempty"`
	McpProxy       *McpProxyReq       `json:"mcp_proxy,omitempty"`
	Cancel         *CancelRequest     `json:"cancel,omitempty"`
	QueryStep      *QueryStepReq      `json:"query_step,omitempty"`
	UploadGrant    *UploadGrant       `json:"upload_grant,omitempty"`
	Snapshot       *SnapshotReq       `json:"snapshot,omitempty"`
	TrustMcp       *TrustMcpReq       `json:"trust_mcp,omitempty"`
	Worktree       *WorktreeReq       `json:"worktree,omitempty"`
	RetireApproval *RetireApprovalReq `json:"retire_approval,omitempty"`
	WorkspacePkg   *WorkspacePkgReq   `json:"workspace_pkg,omitempty"`
}

// DaemonFrame is sent from ws-daemon to Control Plane / Brain.
type DaemonFrame struct {
	ReqID            uint64               `json:"req_id,omitempty"`
	Hello            *Hello               `json:"hello,omitempty"`
	Pong             *Pong                `json:"pong,omitempty"`
	Result           *ResultFrame         `json:"result,omitempty"`
	Error            *ErrorFrame          `json:"error,omitempty"`
	Output           *OutputEvent         `json:"output,omitempty"`
	McpCatalog       *McpCatalogEvt       `json:"mcp_catalog,omitempty"`
	FsChanged        *FsChangedEvt        `json:"fs_changed,omitempty"`
	UploadReq        *RequestUploadGrant  `json:"upload_req,omitempty"`
	WithdrawPresence *WithdrawPresenceEvt `json:"withdraw_presence,omitempty"`
}

type Ping struct {
	UnixMs int64 `json:"unix_ms,omitempty"`
}

type Pong struct {
	UnixMs int64 `json:"unix_ms,omitempty"`
}

type Hello struct {
	WorkspaceID      string   `json:"workspace_id,omitempty"`
	Mode             string   `json:"mode,omitempty"` // CLOUD | LOCAL
	PairToken        string   `json:"pair_token,omitempty"`
	OSArch           string   `json:"os_arch,omitempty"`
	RootHint         string   `json:"root_hint,omitempty"`
	Caps             []string `json:"caps,omitempty"`
	PresenceToken    string   `json:"presence_token,omitempty"`
	LastAckedStepIDs []string `json:"last_acked_step_ids,omitempty"`
}

type RetireApprovalReq struct {
	ApprovalID string `json:"approval_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type WithdrawPresenceEvt struct {
	WorkspaceID   string `json:"workspace_id,omitempty"`
	PresenceToken string `json:"presence_token,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type FsOp string

const (
	FsOpRead   FsOp = "READ"
	FsOpTree   FsOp = "TREE"
	FsOpSearch FsOp = "SEARCH"
	FsOpWrite  FsOp = "WRITE"
	FsOpPatch  FsOp = "PATCH"
	FsOpDelete FsOp = "DELETE"
)

type FsRequest struct {
	Op            FsOp   `json:"op"`
	RelPath       string `json:"rel_path,omitempty"`
	Content       []byte `json:"content,omitempty"`
	ExpectedETag  string `json:"expected_etag,omitempty"`
	QueryPattern  string `json:"query_pattern,omitempty"`
	GlobFilter    string `json:"glob_filter,omitempty"`
	Offset        int64  `json:"offset,omitempty"`
	Limit         int32  `json:"limit,omitempty"`
	RespectIgnore bool   `json:"respect_ignore,omitempty"`
	RefuseUnread  bool   `json:"refuse_unread,omitempty"`
}

type ExecOp string

const (
	ExecOpRun       ExecOp = "RUN"
	ExecOpPtyAttach ExecOp = "PTY_ATTACH"
	ExecOpPtyWrite  ExecOp = "PTY_WRITE"
	ExecOpPtyResize ExecOp = "PTY_RESIZE"
)

type ExecRequest struct {
	Op           ExecOp            `json:"op"`
	Argv         []string          `json:"argv,omitempty"`
	CwdRel       string            `json:"cwd_rel,omitempty"`
	EnvExtra     map[string]string `json:"env_extra,omitempty"`
	KeepPty      bool              `json:"keep_pty,omitempty"`
	TerminalID   string            `json:"terminal_id,omitempty"`
	OutputOffset uint64            `json:"output_offset,omitempty"`
	TimeoutSec   uint32            `json:"timeout_sec,omitempty"`
	Cols         uint32            `json:"cols,omitempty"`
	Rows         uint32            `json:"rows,omitempty"`
	StdinData    []byte            `json:"stdin_data,omitempty"`
}

type McpProxyReq struct {
	RequiredPlacement string `json:"required_placement,omitempty"`
	ServerName        string `json:"server_name"`
	Method            string `json:"method"`
	ParamsJSON        []byte `json:"params_json,omitempty"`
	TimeoutSec        uint32 `json:"timeout_sec,omitempty"`
}

type CancelRequest struct {
	TargetThreadID string `json:"target_thread_id,omitempty"`
	TargetStepID   string `json:"target_step_id,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type QueryStepReq struct {
	TargetStepID string `json:"target_step_id"`
}

type UploadGrant struct {
	ArtifactID   string `json:"artifact_id,omitempty"`
	PresignedURL string `json:"presigned_url,omitempty"`
	Method       string `json:"method,omitempty"`
	LocalRelPath string `json:"local_rel_path,omitempty"`
	MaxBytes     int64  `json:"max_bytes,omitempty"`
}

type RequestUploadGrant struct {
	StepID     string `json:"step_id,omitempty"`
	Filename   string `json:"filename,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	ContentSHA string `json:"content_sha,omitempty"`
}

type SnapshotOp string

const (
	SnapshotOpBackup  SnapshotOp = "BACKUP"
	SnapshotOpRestore SnapshotOp = "RESTORE"
)

type SnapshotReq struct {
	Op                 SnapshotOp `json:"op"`
	SnapshotID         string     `json:"snapshot_id,omitempty"`
	ParentSnapshotID   string     `json:"parent_snapshot_id,omitempty"`
	ManifestUploadURL  string     `json:"manifest_upload_url,omitempty"`
	ArchiveTransferURL string     `json:"archive_transfer_url,omitempty"`
}

type TrustMcpReq struct {
	ConfigSHA256 string `json:"config_sha256"`
}

type WorktreeOp string

const (
	WorktreeOpCreate     WorktreeOp = "CREATE"
	WorktreeOpDiff       WorktreeOp = "DIFF"
	WorktreeOpApplyPatch WorktreeOp = "APPLY_PATCH"
	WorktreeOpRemove     WorktreeOp = "REMOVE"
)

type WorktreeReq struct {
	Op         WorktreeOp `json:"op"`
	WorktreeID string     `json:"worktree_id,omitempty"`
	BaseRef    string     `json:"base_ref,omitempty"`
	PatchBytes []byte     `json:"patch_bytes,omitempty"`
}

type WorkspacePkgOp string

const (
	WorkspacePkgOpInstall   WorkspacePkgOp = "INSTALL"
	WorkspacePkgOpUninstall WorkspacePkgOp = "UNINSTALL"
	WorkspacePkgOpStatus    WorkspacePkgOp = "STATUS"
	WorkspacePkgOpList      WorkspacePkgOp = "LIST"
)

type WorkspacePkgReq struct {
	Op            WorkspacePkgOp    `json:"op"`
	PackageID     string            `json:"package_id,omitempty"`
	Version       string            `json:"version,omitempty"`
	DownloadURL   string            `json:"download_url,omitempty"`
	ArchiveFormat string            `json:"archive_format,omitempty"` // tar.gz | zip
	ChecksumSHA   string            `json:"checksum_sha,omitempty"`
	InlineArchive []byte            `json:"inline_archive,omitempty"`
	Manager       string            `json:"manager,omitempty"` // "" | npm
	MCPSpecJSON   []byte            `json:"mcp_spec_json,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
}

type ResultFrame struct {
	ExitCode     int32  `json:"exit_code,omitempty"`
	Status       string `json:"status,omitempty"` // COMPLETED | RUNNING | FAILED | CANCELLED | NOT_FOUND
	RemoteHandle string `json:"remote_handle,omitempty"`
	OutputOffset uint64 `json:"output_offset,omitempty"`
	ETag         string `json:"etag,omitempty"`
	ArtifactID   string `json:"artifact_id,omitempty"`
	PayloadJSON  []byte `json:"payload_json,omitempty"`
	CwdState     string `json:"cwd_state,omitempty"` // exists | missing
}

type ErrorFrame struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type OutputEvent struct {
	StepID     string `json:"step_id,omitempty"`
	TerminalID string `json:"terminal_id,omitempty"`
	Stream     string `json:"stream,omitempty"` // stdout | stderr | pty
	AbsOffset  uint64 `json:"abs_offset,omitempty"`
	Chunk      []byte `json:"chunk,omitempty"`
	EOF        bool   `json:"eof,omitempty"`
}

type McpCatalogEvt struct {
	ConfigSHA256 string `json:"config_sha256,omitempty"`
	ServersJSON  []byte `json:"servers_json,omitempty"`
	NeedsTrust   bool   `json:"needs_trust,omitempty"`
}

type FsChangedEvt struct {
	RelPaths []string `json:"rel_paths,omitempty"`
	UnixMs   int64    `json:"unix_ms,omitempty"`
}

// --- WorkspaceTunnel gRPC Service ---

const (
	WorkspaceTunnelServiceName = "agent.hands.v1.WorkspaceTunnel"
	WorkspaceTunnelConnectPath = "/agent.hands.v1.WorkspaceTunnel/Connect"

	TunnelRelayServiceName = "agent.hands.v1.TunnelRelay"
	TunnelRelayForwardPath = "/agent.hands.v1.TunnelRelay/Forward"
)

type WorkspaceTunnelServer interface {
	Connect(WorkspaceTunnelConnectServer) error
}

type WorkspaceTunnelConnectServer interface {
	Send(*HostFrame) error
	Recv() (*DaemonFrame, error)
	grpc.ServerStream
}

type workspaceTunnelConnectServer struct {
	grpc.ServerStream
}

func (s *workspaceTunnelConnectServer) Send(m *HostFrame) error {
	return s.ServerStream.SendMsg(m)
}

func (s *workspaceTunnelConnectServer) Recv() (*DaemonFrame, error) {
	m := new(DaemonFrame)
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}

func RegisterWorkspaceTunnelServer(s grpc.ServiceRegistrar, srv WorkspaceTunnelServer) {
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: WorkspaceTunnelServiceName,
		HandlerType: (*WorkspaceTunnelServer)(nil),
		Streams: []grpc.StreamDesc{
			{
				StreamName: "DesktopStream", ServerStreams: true, ClientStreams: true,
				Handler: func(srv any, stream grpc.ServerStream) error {
					server, ok := srv.(DesktopServer)
					if !ok {
						return status.Error(codes.Unimplemented, "desktop disabled")
					}
					return server.DesktopStream(&grpc.GenericServerStream[DesktopFrame, DesktopFrame]{ServerStream: stream})
				},
			}, {
				StreamName: "Connect",
				Handler: func(srv any, stream grpc.ServerStream) error {
					return srv.(WorkspaceTunnelServer).Connect(&workspaceTunnelConnectServer{stream})
				},
				ServerStreams: true,
				ClientStreams: true,
			},
		},
	}, srv)
}

type WorkspaceTunnelClient interface {
	DesktopStream(context.Context, ...grpc.CallOption) (DesktopClient, error)
	Connect(ctx context.Context, opts ...grpc.CallOption) (WorkspaceTunnelConnectClient, error)
}

type WorkspaceTunnelConnectClient interface {
	Send(*DaemonFrame) error
	Recv() (*HostFrame, error)
	grpc.ClientStream
}

type workspaceTunnelClient struct {
	cc grpc.ClientConnInterface
}

func NewWorkspaceTunnelClient(cc grpc.ClientConnInterface) WorkspaceTunnelClient {
	return &workspaceTunnelClient{cc: cc}
}

func (c *workspaceTunnelClient) Connect(ctx context.Context, opts ...grpc.CallOption) (WorkspaceTunnelConnectClient, error) {
	opts = append([]grpc.CallOption{CallOptionForceCodec()}, opts...)
	desc := &grpc.StreamDesc{StreamName: "Connect", ServerStreams: true, ClientStreams: true}
	stream, err := c.cc.NewStream(ctx, desc, WorkspaceTunnelConnectPath, opts...)
	if err != nil {
		return nil, err
	}
	return &workspaceTunnelConnectClient{stream}, nil
}

type workspaceTunnelConnectClient struct {
	grpc.ClientStream
}

func (c *workspaceTunnelConnectClient) Send(m *DaemonFrame) error {
	return c.ClientStream.SendMsg(m)
}

func (c *workspaceTunnelConnectClient) Recv() (*HostFrame, error) {
	m := new(HostFrame)
	if err := c.ClientStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}

// --- TunnelRelay gRPC Service (:9091 Cross-Pod Forward) ---

type TunnelRelayServer interface {
	Forward(TunnelRelayForwardServer) error
}

type TunnelRelayForwardServer interface {
	Send(*DaemonFrame) error
	Recv() (*HostFrame, error)
	grpc.ServerStream
}

type tunnelRelayForwardServer struct {
	grpc.ServerStream
}

func (s *tunnelRelayForwardServer) Send(m *DaemonFrame) error {
	return s.ServerStream.SendMsg(m)
}

func (s *tunnelRelayForwardServer) Recv() (*HostFrame, error) {
	m := new(HostFrame)
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}

func RegisterTunnelRelayServer(s grpc.ServiceRegistrar, srv TunnelRelayServer) {
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: TunnelRelayServiceName,
		HandlerType: (*TunnelRelayServer)(nil),
		Streams: []grpc.StreamDesc{
			{
				StreamName: "Desktop",
				Handler: func(srv any, stream grpc.ServerStream) error {
					r, ok := srv.(DesktopRelayServer)
					if !ok {
						return status.Error(codes.Unimplemented, "desktop relay unavailable")
					}
					return r.RelayDesktop(&grpc.GenericServerStream[DesktopRelayFrame, DesktopRelayFrame]{ServerStream: stream})
				},
				ServerStreams: true, ClientStreams: true,
			},
			{
				StreamName: "Forward",
				Handler: func(srv any, stream grpc.ServerStream) error {
					return srv.(TunnelRelayServer).Forward(&tunnelRelayForwardServer{stream})
				},
				ServerStreams: true,
				ClientStreams: true,
			},
		},
	}, srv)
}

type TunnelRelayClient interface {
	Forward(ctx context.Context, opts ...grpc.CallOption) (TunnelRelayForwardClient, error)
}

type TunnelRelayForwardClient interface {
	Send(*HostFrame) error
	Recv() (*DaemonFrame, error)
	grpc.ClientStream
}

type tunnelRelayClient struct {
	cc grpc.ClientConnInterface
}

func NewTunnelRelayClient(cc grpc.ClientConnInterface) TunnelRelayClient {
	return &tunnelRelayClient{cc: cc}
}

func (c *tunnelRelayClient) Forward(ctx context.Context, opts ...grpc.CallOption) (TunnelRelayForwardClient, error) {
	opts = append([]grpc.CallOption{CallOptionForceCodec()}, opts...)
	desc := &grpc.StreamDesc{StreamName: "Forward", ServerStreams: true, ClientStreams: true}
	stream, err := c.cc.NewStream(ctx, desc, TunnelRelayForwardPath, opts...)
	if err != nil {
		return nil, err
	}
	return &tunnelRelayForwardClient{stream}, nil
}

type tunnelRelayForwardClient struct {
	grpc.ClientStream
}

func (c *tunnelRelayForwardClient) Send(m *HostFrame) error {
	return c.ClientStream.SendMsg(m)
}

func (c *tunnelRelayForwardClient) Recv() (*DaemonFrame, error) {
	m := new(DaemonFrame)
	if err := c.ClientStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}

// DesktopRelayFrame stays on the authenticated control-plane relay service.
type DesktopRelayFrame struct {
	Kind        string `json:"kind"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	BotID       string `json:"bot_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Data        []byte `json:"data,omitempty"`
}

type DesktopRelayServer interface {
	RelayDesktop(grpc.BidiStreamingServer[DesktopRelayFrame, DesktopRelayFrame]) error
}

func OpenDesktopRelay(ctx context.Context, cc grpc.ClientConnInterface) (grpc.BidiStreamingClient[DesktopRelayFrame, DesktopRelayFrame], error) {
	stream, err := cc.NewStream(ctx, &grpc.StreamDesc{StreamName: "Desktop", ServerStreams: true, ClientStreams: true}, "/"+TunnelRelayServiceName+"/Desktop", CallOptionForceCodec())
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[DesktopRelayFrame, DesktopRelayFrame]{ClientStream: stream}, nil
}

type DesktopReq struct {
	BotID    string          `json:"bot_id"`
	Op       string          `json:"op"`
	Args     json.RawMessage `json:"args,omitempty"`
	StreamID string          `json:"stream_id,omitempty"`
}
type DesktopFrame struct {
	StreamID    string `json:"stream_id"`
	WorkspaceID string `json:"workspace_id"`
	BotID       string `json:"bot_id"`
	Kind        string `json:"kind"`
	Data        []byte `json:"data,omitempty"`
	Error       string `json:"error,omitempty"`
}
type DesktopClient = grpc.BidiStreamingClient[DesktopFrame, DesktopFrame]
type DesktopServer interface {
	DesktopStream(grpc.BidiStreamingServer[DesktopFrame, DesktopFrame]) error
}

func (c *workspaceTunnelClient) DesktopStream(ctx context.Context, opts ...grpc.CallOption) (DesktopClient, error) {
	stream, err := c.cc.NewStream(ctx, &grpc.StreamDesc{StreamName: "DesktopStream", ServerStreams: true, ClientStreams: true}, "/"+WorkspaceTunnelServiceName+"/DesktopStream", append([]grpc.CallOption{CallOptionForceCodec()}, opts...)...)
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[DesktopFrame, DesktopFrame]{ClientStream: stream}, nil
}
