# syntax=docker/dockerfile:1
#
# ColdTrace images, one build per target:
#
#   docker build --target go     -t coldtrace-go .      # every Go binary (api, ingestor, …)
#   docker build --target broker -t coldtrace-broker .  # Mosquitto with dynamic security
#   docker build --target web    -t coldtrace-web .     # SvelteKit dashboard (adapter-node)
#
# The staging services (infra/staging) all run these three images at the
# same commit; see docs/operations/staging.md.

ARG GO_IMAGE=golang:1.26-alpine
ARG NODE_IMAGE=node:22-alpine
ARG ALPINE_IMAGE=alpine:3.22
ARG MOSQUITTO_IMAGE=eclipse-mosquitto:2.0.23

# --- Go binaries ------------------------------------------------------------

FROM ${GO_IMAGE} AS go-build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY VERSION ./
# Migrations and SQL are embedded in the binaries; nothing else is copied.
# VERSION is stamped into main.version (reported by GET /api/v1/health).
RUN version="$(cat VERSION)"; \
    for d in cmd/*/; do \
      name="$(basename "$d")"; \
      go build -trimpath -ldflags="-s -w -X main.version=$version" -o "/out/coldtrace-$name" "./$d" || exit 1; \
    done

FROM ${ALPINE_IMAGE} AS go
# tzdata: organizations keep their own time zones. The shell and the scripts
# below run the staging pre-deploy step, the simulator soak (also the public
# demo's simulator) and the public demo's nightly reset.
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -H -u 10001 coldtrace
COPY --from=go-build /out/ /usr/local/bin/
COPY --chmod=0755 deploy/staging/predeploy.sh /usr/local/bin/coldtrace-predeploy
COPY --chmod=0755 deploy/staging/soak.sh /usr/local/bin/coldtrace-soak
COPY --chmod=0755 deploy/staging/demo-reset.sh /usr/local/bin/coldtrace-demo-reset
USER 10001:10001
ENV COLDTRACE_HTTP_ADDR=:8080 \
    COLDTRACE_LOG_FORMAT=json
EXPOSE 8080
CMD ["coldtrace-api"]

# --- MQTT broker ------------------------------------------------------------

FROM ${MOSQUITTO_IMAGE} AS broker
COPY deploy/mosquitto/mosquitto.conf /mosquitto/config/mosquitto.conf
COPY --chmod=0755 deploy/staging/broker-entrypoint.sh /usr/local/bin/coldtrace-broker-entrypoint
EXPOSE 1883
# Starts as root to create and own the dynamic security file on the mounted
# disk; Mosquitto itself drops to the mosquitto user.
ENTRYPOINT ["/usr/local/bin/coldtrace-broker-entrypoint"]

# --- SvelteKit dashboard ----------------------------------------------------

FROM ${NODE_IMAGE} AS web-build
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM ${NODE_IMAGE} AS web
WORKDIR /app
# adapter-node bundles every dependency into build/; the dashboard has no
# runtime node_modules.
COPY --from=web-build /web/build ./build
COPY --from=web-build /web/package.json ./
ENV NODE_ENV=production \
    HOST=0.0.0.0 \
    PORT=3000
USER node
EXPOSE 3000
CMD ["node", "build"]
