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

	pbcat "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/catalogo/v1"
	pbcli "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/clientes/v1"
	pbinv "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/inventario/v1"
	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/organizacion/v1"
	pbpre "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/precios/v1"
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

type servidorCatalogo struct {
	pbcat.UnimplementedCatalogoServiceServer
	tenants []string
}

func (s *servidorCatalogo) SolicitarSnapshots(_ context.Context, r *pbcat.SolicitarSnapshotsRequest) (*pbcat.SolicitarSnapshotsResponse, error) {
	s.tenants = r.GetTenantIds()
	return &pbcat.SolicitarSnapshotsResponse{EventosEncolados: 3}, nil
}

func TestSolicitar_Catalogo(t *testing.T) {
	lis := bufconn.Listen(1 << 16)
	gs, s := grpc.NewServer(), &servidorCatalogo{}
	pbcat.RegisterCatalogoServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	c, err := NuevoCatalogo("passthrough:///bufnet", tokenFijo("tok"), 5*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Cerrar() })
	if n, err := c.Solicitar(t.Context(), []string{"a"}); err != nil || n != 3 || !slices.Equal(s.tenants, []string{"a"}) {
		t.Fatalf("n=%d err=%v tenants=%v", n, err, s.tenants)
	}
	if _, err := NuevoCatalogo("", tokenFijo("x"), time.Second); err == nil {
		t.Fatal("sin dirección debe fallar")
	}
}

type servidorClientes struct {
	pbcli.UnimplementedClientesServiceServer
	tenants []string
}

func (s *servidorClientes) SolicitarSnapshots(_ context.Context, r *pbcli.SolicitarSnapshotsRequest) (*pbcli.SolicitarSnapshotsResponse, error) {
	s.tenants = r.GetTenantIds()
	return &pbcli.SolicitarSnapshotsResponse{EventosEncolados: 3}, nil
}

func TestSolicitar_Clientes(t *testing.T) {
	lis := bufconn.Listen(1 << 16)
	gs, s := grpc.NewServer(), &servidorClientes{}
	pbcli.RegisterClientesServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	c, err := NuevoClientes("passthrough:///bufnet", tokenFijo("tok"), 5*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Cerrar() })
	if n, err := c.Solicitar(t.Context(), []string{"a"}); err != nil || n != 3 || !slices.Equal(s.tenants, []string{"a"}) {
		t.Fatalf("n=%d err=%v tenants=%v", n, err, s.tenants)
	}
	if _, err := NuevoClientes("", tokenFijo("x"), time.Second); err == nil {
		t.Fatal("sin dirección debe fallar")
	}
}

type servidorInventario struct {
	pbinv.UnimplementedInventarioServiceServer
	tenants []string
}

func (s *servidorInventario) SolicitarSnapshots(_ context.Context, r *pbinv.SolicitarSnapshotsRequest) (*pbinv.SolicitarSnapshotsResponse, error) {
	s.tenants = r.GetTenantIds()
	return &pbinv.SolicitarSnapshotsResponse{EventosEncolados: 3}, nil
}

func TestSolicitar_Inventario(t *testing.T) {
	lis := bufconn.Listen(1 << 16)
	gs, s := grpc.NewServer(), &servidorInventario{}
	pbinv.RegisterInventarioServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	c, err := NuevoInventario("passthrough:///bufnet", tokenFijo("tok"), 5*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Cerrar() })
	if n, err := c.Solicitar(t.Context(), []string{"a"}); err != nil || n != 3 || !slices.Equal(s.tenants, []string{"a"}) {
		t.Fatalf("n=%d err=%v tenants=%v", n, err, s.tenants)
	}
	if _, err := NuevoInventario("", tokenFijo("x"), time.Second); err == nil {
		t.Fatal("sin dirección debe fallar")
	}
}

type servidorPrecios struct {
	pbpre.UnimplementedMotorPreciosServiceServer
	tenants []string
}

func (s *servidorPrecios) SolicitarSnapshots(_ context.Context, r *pbpre.SolicitarSnapshotsRequest) (*pbpre.SolicitarSnapshotsResponse, error) {
	s.tenants = r.GetTenantIds()
	return &pbpre.SolicitarSnapshotsResponse{EventosEncolados: 3}, nil
}

func (s *servidorPrecios) Cotizar(ctx context.Context, r *pbpre.CotizarRequest) (*pbpre.CotizarResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if _, hay := ctx.Deadline(); !hay || !slices.Equal(md.Get("authorization"), []string{"Bearer tok"}) {
		return nil, status.Error(codes.Unauthenticated, "sin token o sin plazo")
	}
	if r.GetTenantId() == "" {
		return nil, status.Error(codes.FailedPrecondition, "rechazo")
	}
	return &pbpre.CotizarResponse{Totales: &pbpre.Totales{Total: "1.00"}}, nil
}

func TestPrecios(t *testing.T) {
	lis := bufconn.Listen(1 << 16)
	gs, s := grpc.NewServer(), &servidorPrecios{}
	pbpre.RegisterMotorPreciosServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	c, err := NuevoPrecios("passthrough:///bufnet", tokenFijo("tok"), 5*time.Second,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Cerrar() })
	if n, err := c.Solicitar(t.Context(), []string{"a"}); err != nil || n != 3 || !slices.Equal(s.tenants, []string{"a"}) {
		t.Fatalf("n=%d err=%v tenants=%v", n, err, s.tenants)
	}
	if r, err := c.Cotizar(t.Context(), &pbpre.CotizarRequest{TenantId: "a"}); err != nil || r.GetTotales().GetTotal() != "1.00" {
		t.Fatalf("%v %v", r, err)
	}
	if _, err := c.Cotizar(t.Context(), &pbpre.CotizarRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v", err)
	}
	if _, err := NuevoPrecios("", tokenFijo("x"), time.Second); err == nil {
		t.Fatal("sin dirección debe fallar")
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
