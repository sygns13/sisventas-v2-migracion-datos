# syntax=docker/dockerfile:1
# Imagen de la CLI migracion-datos (ADR-017): multi-stage → distroless estática, usuario no root.
# libs-go llega como contexto adicional (go.mod: replace => ../libs-go):
#   docker build --build-context libs-go=../libs-go .
# Las imágenes base se fijan en ../plataforma/versions.env (SV_IMG_GO, SV_IMG_DISTROLESS).
ARG SV_IMG_GO
ARG SV_IMG_DISTROLESS

FROM ${SV_IMG_GO} AS build
ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src/migracion-datos
COPY --from=libs-go go.mod go.sum /src/libs-go/
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY --from=libs-go . /src/libs-go/
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/migracion-datos ./cmd/migracion-datos

FROM ${SV_IMG_DISTROLESS}
COPY --from=build /out/migracion-datos /migracion-datos
USER 65532:65532
ENTRYPOINT ["/migracion-datos"]
