package snapshots

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/organizacion/v1"
)

type tokenFijo string

func (t tokenFijo) Token(context.Context) (string, error) { return string(t), nil }

type servidor struct {
	pb.UnimplementedOrganizacionServiceServer
	auth    []string
	tenants []string
	err     error
}

func (s *servidor) SolicitarSnapshots(ctx context.Context, r *pb.SolicitarSnapshotsRequest) (*pb.SolicitarSnapshotsResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.auth, s.tenants = md.Get("authorization"), r.GetTenantIds()
	if s.err != nil {
		return nil, s.err
	}
	return &pb.SolicitarSnapshotsResponse{EventosEncolados: int32(len(r.GetTenantIds()))}, nil
}

func iniciar(t *testing.T, s *servidor) *Cliente {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	gs := grpc.NewServer()
	pb.RegisterOrganizacionServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	c, err := Nuevo("passthrough:///bufnet", tokenFijo("tok"), 5*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Cerrar() })
	return c
}

func TestSolicitar(t *testing.T) {
	s := &servidor{}
	c := iniciar(t, s)
	n, err := c.Solicitar(t.Context(), []string{"a", "b"})
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if !slices.Equal(s.tenants, []string{"a", "b"}) || !slices.Equal(s.auth, []string{"Bearer tok"}) {
		t.Fatalf("tenants=%v auth=%v", s.tenants, s.auth)
	}
}

func TestSolicitar_Errores(t *testing.T) {
	s := &servidor{err: status.Error(codes.PermissionDenied, "no")}
	c := iniciar(t, s)
	if _, err := c.Solicitar(t.Context(), []string{"a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err=%v", err)
	}
	if _, err := c.Solicitar(t.Context(), nil); err == nil {
		t.Fatal("sin tenants debe fallar (vacío = todos)")
	}
	if _, err := Nuevo("", tokenFijo("x"), time.Second); err == nil {
		t.Fatal("sin dirección debe fallar")
	}
}
