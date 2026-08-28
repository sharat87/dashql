# -------- Frontend build stage --------
# staticfs_prod.go embeds frontend/dist (//go:embed all:frontend/dist), so the
# bundle must exist before Go compiles. frontend/dist is gitignored and not
# committed, so we build it here and copy it into the Go stage.
FROM node:22-alpine AS frontend
WORKDIR /app

# Lockfile + manifests first for layer caching. Pin pnpm to v10 to match the
# local toolchain and ensure esbuild's install script runs as expected.
COPY package.json pnpm-lock.yaml ./
RUN corepack enable && corepack prepare pnpm@10 --activate && pnpm install --frozen-lockfile

# Sources + build script, then produce frontend/dist/.
COPY build.mjs ./
COPY frontend ./frontend
RUN node build.mjs

# -------- Go build stage --------
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0

# Cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

# Full source, then the freshly-built frontend bundle from the stage above.
COPY . .
COPY --from=frontend /app/frontend/dist ./frontend/dist
RUN go build -ldflags="-w -s" -o /out/server ./cmd/server

# -------- Runtime stage --------
# Static Go binary; alpine + ca-certificates for outbound HTTPS (DeepInfra,
# Resend, Postgres over TLS when configured).
FROM alpine:3.22
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=build /out/server ./server

# The app also honors a runtime-injected $PORT; 7050 is just the container
# default when none is provided.
ENV PORT=7050
EXPOSE 7050

CMD ["./server"]
