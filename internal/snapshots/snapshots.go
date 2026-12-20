// Package snapshots pide a Organización un OrganizacionSnapshot por tenant
// (gRPC interno SolicitarSnapshots, 03 design §3.2; ADR-015 §7) con la cuenta
// de servicio svc-migracion (permiso organizacion:snapshots, R216). El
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

	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/organizacion/v1"
)

// Cliente gRPC de Organización.
type Cliente struct {
	conn    *grpc.ClientConn
	cli     pb.OrganizacionServiceClient
	timeout time.Duration
}

// Nuevo conecta (perezosamente) con addr, p. ej. organizacion:9090 en la red
// interna. Texto plano: solo dentro de sv-internal, sin puertos publicados
// (ADR-019 punto 4); el token va en cada llamada (auth.CredencialesRPC).
func Nuevo(addr string, tokens auth.FuenteToken, timeout time.Duration, opts ...grpc.DialOption) (*Cliente, error) {
	if addr == "" {
		return nil, errors.New("snapshots: falta la dirección del gRPC de organizacion")
	}
	base := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.CredencialesRPC(tokens, true)),
	}
	conn, err := grpc.NewClient(addr, append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("snapshots: %w", err)
	}
	return &Cliente{conn: conn, cli: pb.NewOrganizacionServiceClient(conn), timeout: timeout}, nil
}

// Solicitar encola un snapshot por tenant y devuelve cuántos encoló el
// servicio. Con deadline propio (timeout) dentro del de la corrida.
func (c *Cliente) Solicitar(ctx context.Context, tenants []string) (int, error) {
	if len(tenants) == 0 {
		return 0, errors.New("snapshots: sin tenants (vacío pediría todos)")
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	r, err := c.cli.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{TenantIds: tenants})
	if err != nil {
		return 0, fmt.Errorf("SolicitarSnapshots: %w", err)
	}
	return int(r.GetEventosEncolados()), nil
}

// Cerrar libera la conexión.
func (c *Cliente) Cerrar() error { return c.conn.Close() }
