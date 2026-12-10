# The product UI: built once, then embedded into the Go binary.
FROM node:24-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY api ../api
COPY web ./
RUN npm run build

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
# GO_TAGS=mutation builds the eval's deliberate breaks in (switched by EVAL_MUTATION); never for
# a real deployment. The default build has none of that code.
ARG GO_TAGS=""
RUN CGO_ENABLED=0 go build -trimpath -tags "$GO_TAGS" -o /out/ ./cmd/... && mkdir -p /audit

# No shell, no package manager: only the binaries, running as a non-root user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /usr/local/bin/
# Where the audit history is exported when AUDIT_EXPORT_DIR points here: owned by the app's user.
COPY --from=build --chown=65532:65532 /audit /audit
EXPOSE 8000
HEALTHCHECK --interval=2s --retries=30 CMD ["healthcheck"]
# Run `migrate` as a one-off step before rolling out new API containers (Fly: release_command).
CMD ["api"]
