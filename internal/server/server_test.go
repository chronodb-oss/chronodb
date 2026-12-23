package server

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"google.golang.org/grpc/metadata"
)

type streamRecorder[T any] struct {
	ctx  context.Context
	msgs []*T
}

func newStreamRecorder[T any]() *streamRecorder[T] {
	return &streamRecorder[T]{ctx: context.Background()}
}

func (s *streamRecorder[T]) Send(m *T) error {
	s.msgs = append(s.msgs, m)
	return nil
}

func (s *streamRecorder[T]) SetHeader(metadata.MD) error  { return nil }
func (s *streamRecorder[T]) SendHeader(metadata.MD) error { return nil }
func (s *streamRecorder[T]) SetTrailer(metadata.MD)       {}
func (s *streamRecorder[T]) Context() context.Context     { return s.ctx }
func (s *streamRecorder[T]) SendMsg(any) error            { return nil }
func (s *streamRecorder[T]) RecvMsg(any) error            { return io.EOF }

func seedService(t *testing.T) *Service {
	t.Helper()
	db, err := engine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ex := db.Executor()
	edges := []*core.Edge{
		{
			ID:        1,
			Source:    1,
			Target:    2,
			Relation:  7,
			Vector:    vector.QuantizeSQ8([]float32{0.9, 0.1, 0, 0}),
			CommitT:   1001,
			ValidFrom: 10,
			ValidTo:   core.CurrentValidTo,
			Payload:   []byte("a"),
		},
		{
			ID:        2,
			Source:    2,
			Target:    3,
			Relation:  9,
			Vector:    vector.QuantizeSQ8([]float32{0.8, 0.2, 0, 0}),
			CommitT:   1002,
			ValidFrom: 20,
			ValidTo:   50,
			Payload:   []byte("b"),
		},
	}
	for _, e := range edges {
		if err := ex.AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	return New(db)
}

func TestGetEdgeAndCloseEdge(t *testing.T) {
	svc := seedService(t)

	got, err := svc.GetEdge(context.Background(), &chronodbv1.GetEdgeRequest{Id: 1, ValidAt: 25})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetEdge().GetId() != 1 {
		t.Fatalf("expected id=1, got %d", got.GetEdge().GetId())
	}

	closed, err := svc.CloseEdge(context.Background(), &chronodbv1.CloseEdgeRequest{
		Id:      1,
		ValidTo: 30,
		CommitT: 2001,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !closed.GetClosed() {
		t.Fatal("expected closed=true")
	}

	if _, err := svc.GetEdge(context.Background(), &chronodbv1.GetEdgeRequest{Id: 1, ValidAt: 31}); err == nil {
		t.Fatal("expected edge to be closed at valid_at=31")
	}
}

func TestListEdgesAndTemporalFilter(t *testing.T) {
	svc := seedService(t)

	resp, err := svc.ListEdges(context.Background(), &chronodbv1.ListEdgesRequest{
		Limit:   10,
		Offset:  0,
		ValidAt: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetEdges()) != 1 {
		t.Fatalf("expected 1 live edge at valid_at=60, got %d", len(resp.GetEdges()))
	}
	if resp.GetEdges()[0].GetId() != 1 {
		t.Fatalf("expected id=1, got %d", resp.GetEdges()[0].GetId())
	}
}

func TestCompareSnapshots(t *testing.T) {
	svc := seedService(t)
	d := filepath.Join(svc.db.DataDir(), "snapshots")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	l := filepath.Join(d, "left.snap")
	r := filepath.Join(d, "right.snap")
	if err := os.WriteFile(l, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r, []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := svc.CompareSnapshots(context.Background(), &chronodbv1.CompareSnapshotsRequest{
		LeftPath:  l,
		RightPath: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetEqual() {
		t.Fatal("expected snapshots to differ")
	}
	if out.GetSizeDeltaBytes() != 1 {
		t.Fatalf("expected size delta=1, got %d", out.GetSizeDeltaBytes())
	}
}

func TestExportAndRestoreSnapshotStreams(t *testing.T) {
	svc := seedService(t)
	path := filepath.Join(svc.db.DataDir(), "snapshots", "export.snap")

	exp := newStreamRecorder[chronodbv1.ExportProgress]()
	if err := svc.ExportSnapshot(&chronodbv1.ExportSnapshotRequest{DestinationPath: path}, exp); err != nil {
		t.Fatal(err)
	}
	if len(exp.msgs) < 2 {
		t.Fatalf("expected at least 2 export progress events, got %d", len(exp.msgs))
	}
	last := exp.msgs[len(exp.msgs)-1]
	if last.GetStatus() != "completed" || last.GetTotalBytes() == 0 {
		t.Fatalf("unexpected export completion: status=%q total=%d", last.GetStatus(), last.GetTotalBytes())
	}

	res := newStreamRecorder[chronodbv1.RestoreProgress]()
	if err := svc.RestoreSnapshot(&chronodbv1.RestoreSnapshotRequest{SourcePath: path}, res); err != nil {
		t.Fatal(err)
	}
	if len(res.msgs) < 2 {
		t.Fatalf("expected at least 2 restore progress events, got %d", len(res.msgs))
	}
	if res.msgs[len(res.msgs)-1].GetStatus() != "completed" {
		t.Fatal("expected restore completed status")
	}
}

func TestStreamProjectionAndRunBenchmark(t *testing.T) {
	svc := seedService(t)

	proj := newStreamRecorder[chronodbv1.ProjectionBatch]()
	if err := svc.StreamProjection(&chronodbv1.StreamProjectionRequest{
		ValidAt:   25,
		MaxPoints: 10,
		BatchSize: 1,
	}, proj); err != nil {
		t.Fatal(err)
	}
	if len(proj.msgs) < 2 {
		t.Fatalf("expected at least one projection batch plus done, got %d", len(proj.msgs))
	}
	if !proj.msgs[len(proj.msgs)-1].GetDone() {
		t.Fatal("expected final projection message with done=true")
	}

	bench := newStreamRecorder[chronodbv1.BenchmarkProgress]()
	if err := svc.RunBenchmark(&chronodbv1.RunBenchmarkRequest{
		QueryCount: 2,
		K:          2,
	}, bench); err != nil {
		t.Fatal(err)
	}
	if len(bench.msgs) < 2 {
		t.Fatalf("expected prepare + done benchmark events, got %d", len(bench.msgs))
	}
	if !bench.msgs[len(bench.msgs)-1].GetDone() {
		t.Fatal("expected final benchmark event with done=true")
	}
}

func TestHealthReportsTheReleaseVersion(t *testing.T) {
	defer func(v string) { Version = v }(Version)
	Version = "1.2.3"
	health, err := seedService(t).Health(context.Background(), &chronodbv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if health.GetVersion() != "1.2.3" {
		t.Fatalf("version = %q, want 1.2.3", health.GetVersion())
	}
}

func TestSessionAndConnectionSettingsFlow(t *testing.T) {
	svc := seedService(t)

	health, err := svc.Health(context.Background(), &chronodbv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if health.GetStatus() != "ok" {
		t.Fatalf("expected health status ok, got %q", health.GetStatus())
	}

	login, err := svc.Login(context.Background(), &chronodbv1.LoginRequest{Username: "webui"})
	if err != nil {
		t.Fatal(err)
	}
	if login.GetSessionToken() == "" {
		t.Fatal("expected non-empty session token")
	}

	me, err := svc.WhoAmI(context.Background(), &chronodbv1.WhoAmIRequest{SessionToken: login.GetSessionToken()})
	if err != nil {
		t.Fatal(err)
	}
	if !me.GetAuthenticated() || me.GetUsername() != "webui" {
		t.Fatalf("expected authenticated webui, got auth=%v user=%q", me.GetAuthenticated(), me.GetUsername())
	}

	_, err = svc.SetConnectionSettings(context.Background(), &chronodbv1.SetConnectionSettingsRequest{
		SessionToken: login.GetSessionToken(),
		Settings: &chronodbv1.ConnectionSettings{
			GrpcEndpoint:   "http://127.0.0.1:50051",
			UseTls:         false,
			ConnectionName: "ui local",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := svc.GetConnectionSettings(context.Background(), &chronodbv1.GetConnectionSettingsRequest{
		SessionToken: login.GetSessionToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetSettings().GetGrpcEndpoint() != "http://127.0.0.1:50051" {
		t.Fatalf("unexpected endpoint: %q", got.GetSettings().GetGrpcEndpoint())
	}

	_, err = svc.Logout(context.Background(), &chronodbv1.LogoutRequest{SessionToken: login.GetSessionToken()})
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.WhoAmI(context.Background(), &chronodbv1.WhoAmIRequest{SessionToken: login.GetSessionToken()})
	if err != nil {
		t.Fatal(err)
	}
	if after.GetAuthenticated() {
		t.Fatal("expected logged-out session to be unauthenticated")
	}
}
