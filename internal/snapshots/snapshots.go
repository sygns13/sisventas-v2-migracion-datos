// Package snapshots pide a un servicio v2 el *Snapshot de cada tenant (gRPC
// interno SolicitarSnapshots, 03 y 04 design §3.2; ADR-015 §7) con la cuenta
// de servicio svc-migracion (permiso <servicio>:snapshots, R216, R354). El
// payload lo arma el servicio y sale por su outbox: la migración no duplica
// el formato del evento.
package snapshots

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sygns13/sisventas-v2-libs-go/auth"

	pbcat "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/catalogo/v1"
	pbcli "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/clientes/v1"
	pbinv "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/inventario/v1"
	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/organizacion/v1"
	pbpre "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/precios/v1"
)

// Cliente gRPC de un servicio.
type Cliente struct {
	conn      *grpc.ClientConn
	solicitar func(ctx context.Context, tenants []string) (int32, error)
	timeout   time.Duration
}

// Nuevo: cliente de Organización (p. ej. organizacion:9090).
func Nuevo(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Cliente, error) {
	c, err := conectar(addr, "organizacion", tokens, timeout, opts)
	if err != nil {
		return nil, err
	}
	cli := pb.NewOrganizacionServiceClient(c.conn)
	c.solicitar = func(ctx context.Context, tenants []string) (int32, error) {
		r, err := cli.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{TenantIds: tenants})
		return r.GetEventosEncolados(), err
	}
	return c, nil
}

// NuevoCatalogo: cliente de Catálogo (p. ej. catalogo:9090). Los eventos que
// cuenta Solicitar son páginas de CatalogoSnapshot.
func NuevoCatalogo(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Cliente, error) {
	c, err := conectar(addr, "catalogo", tokens, timeout, opts)
	if err != nil {
		return nil, err
	}
	cli := pbcat.NewCatalogoServiceClient(c.conn)
	c.solicitar = func(ctx context.Context, tenants []string) (int32, error) {
		r, err := cli.SolicitarSnapshots(ctx, &pbcat.SolicitarSnapshotsRequest{TenantIds: tenants})
		return r.GetEventosEncolados(), err
	}
	return c, nil
}

// NuevoClientes: cliente de Clientes (p. ej. clientes:9090). Los eventos que
// cuenta Solicitar son páginas de ClientesSnapshot.
func NuevoClientes(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Cliente, error) {
	c, err := conectar(addr, "clientes", tokens, timeout, opts)
	if err != nil {
		return nil, err
	}
	cli := pbcli.NewClientesServiceClient(c.conn)
	c.solicitar = func(ctx context.Context, tenants []string) (int32, error) {
		r, err := cli.SolicitarSnapshots(ctx, &pbcli.SolicitarSnapshotsRequest{TenantIds: tenants})
		return r.GetEventosEncolados(), err
	}
	return c, nil
}

// NuevoInventario: cliente de Inventario (p. ej. inventario:9090). Los eventos
// que cuenta Solicitar son páginas de InventarioSnapshot.
func NuevoInventario(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Cliente, error) {
	c, err := conectar(addr, "inventario", tokens, timeout, opts)
	if err != nil {
		return nil, err
	}
	cli := pbinv.NewInventarioServiceClient(c.conn)
	c.solicitar = func(ctx context.Context, tenants []string) (int32, error) {
		r, err := cli.SolicitarSnapshots(ctx, &pbinv.SolicitarSnapshotsRequest{TenantIds: tenants})
		return r.GetEventosEncolados(), err
	}
	return c, nil
}

// Precios: cliente del motor de Precios. Además de los snapshots, cotiza (06
// T9: la verificación recalcula ventas del legado; permiso precios:cotizar).
type Precios struct {
	*Cliente
	motor pbpre.MotorPreciosServiceClient
}

// NuevoPrecios: cliente de Precios (p. ej. precios:9090). Los eventos que
// cuenta Solicitar son páginas de PreciosSnapshot.
func NuevoPrecios(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Precios, error) {
	c, err := conectar(addr, "precios", tokens, timeout, opts)
	if err != nil {
		return nil, err
	}
	cli := pbpre.NewMotorPreciosServiceClient(c.conn)
	c.solicitar = func(ctx context.Context, tenants []string) (int32, error) {
		r, err := cli.SolicitarSnapshots(ctx, &pbpre.SolicitarSnapshotsRequest{TenantIds: tenants})
		return r.GetEventosEncolados(), err
	}
	return &Precios{Cliente: c, motor: cli}, nil
}

// Cotizar calcula un documento, con el deadline propio del cliente. El error
// es el status gRPC, sin envolver: un rechazo lleva DetalleRechazo.
func (p *Precios) Cotizar(ctx context.Context, r *pbpre.CotizarRequest) (*pbpre.CotizarResponse, error) {
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	return p.motor.Cotizar(ctx, r)
}

// conectar abre (perezosamente) la conexión en la red interna. Texto plano: solo dentro de sv-internal, sin puertos publicados
// (ADR-019 punto 4); el token va en cada llamada (auth.CredencialesRPC).
func conectar(addr, servicio string, tokens auth.FuenteToken, timeout time.Duration, opts []grpc.DialOption) (*Cliente, error) {
	if addr == "" {
		return nil, fmt.Errorf("snapshots: falta la dirección del gRPC de %s", servicio)
	}
	base := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.CredencialesRPC(tokens, true)),
	}
	conn, err := grpc.NewClient(addr, append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("snapshots: %w", err)
	}
	return &Cliente{conn: conn, timeout: timeout}, nil
}

// Solicitar encola el snapshot de cada tenant y devuelve cuántos eventos
// encoló el servicio. Con deadline propio (timeout) dentro del de la corrida.
func (c *Cliente) Solicitar(ctx context.Context, tenants []string) (int, error) {
	if len(tenants) == 0 {
		return 0, errors.New("snapshots: sin tenants (vacío pediría todos)")
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	n, err := c.solicitar(ctx, tenants)
	if err != nil {
		return 0, fmt.Errorf("SolicitarSnapshots: %w", err)
	}
	return int(n), nil
}

// Cerrar libera la conexión.
func (c *Cliente) Cerrar() error { return c.conn.Close() }
