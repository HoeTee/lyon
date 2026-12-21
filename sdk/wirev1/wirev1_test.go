package wirev1

import (
	"encoding/json"
	"testing"
	"time"
)

func TestWorkspacePkgOpValidation(t *testing.T) {
	for _, op := range []WorkspacePkgOp{
		WorkspacePkgOpInstall,
		WorkspacePkgOpUninstall,
		WorkspacePkgOpStatus,
		WorkspacePkgOpList,
	} {
		if !op.Valid() {
			t.Fatalf("expected op %q to be valid", op)
		}
	}
	for _, bad := range []WorkspacePkgOp{"", "SYNC", "install", "DELETE"} {
		if bad.Valid() {
			t.Fatalf("expected op %q to be invalid", bad)
		}
	}
}

func TestWorkspacePkgPayloadJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	in := WorkspacePkgPayload{
		Op:            WorkspacePkgOpInstall,
		PackageID:     "shipwright",
		Version:       "1.2.3",
		ArchiveURL:    "https://minio.local/pkgs/shipwright.zip",
		ArchiveFormat: "zip",
		ChecksumSHA:   "2589614ec291894cd2ffec6585d6558b1cf0b145",
		MCPSpecJSON:   json.RawMessage(`{"name":"demo"}`),
		Env:           map[string]string{"FOO": "bar"},
		Packages: []WorkspacePkgState{
			{
				PackageID:   "shipwright",
				Version:     "1.2.3",
				ChecksumSHA: "2589614ec291894cd2ffec6585d6558b1cf0b145",
				Status:      "SYNCED",
				LocalPath:   "pkgs/shipwright",
				UpdatedAt:   now,
			},
		},
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got WorkspacePkgPayload
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Op != WorkspacePkgOpInstall || got.PackageID != "shipwright" || len(got.Packages) != 1 || got.Packages[0].Status != "SYNCED" {
		t.Fatalf("unexpected round-trip payload: %+v", got)
	}
}
