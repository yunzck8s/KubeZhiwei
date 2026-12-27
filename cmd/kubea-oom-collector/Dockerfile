FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY internal/hprof/ internal/hprof/
COPY cmd/kubea-oom-collector/ cmd/kubea-oom-collector/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /collector ./cmd/kubea-oom-collector

FROM scratch
COPY --from=builder /collector /usr/local/bin/kubea-oom-collector
USER 65532
ENTRYPOINT ["/usr/local/bin/kubea-oom-collector"]
