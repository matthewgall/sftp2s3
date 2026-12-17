# Build stage. Base image pinned by digest for reproducible builds.
FROM golang:1.26-alpine@sha256:22fd5e8c283a9b316d354936249e36b061c10f6861331230732988d7c39ad3af AS builder

WORKDIR /src

# Build metadata can be passed in for reproducible, traceable images; the
# defaults keep a bare `docker build` working.
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# -trimpath + -buildvcs=false make the output byte-reproducible for given inputs.
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT} -X main.BuildDate=${BUILD_DATE}" \
    -o sftp2s3 ./cmd/sftp2s3

# Runtime stage. Alpine pinned by digest (was alpine:latest).
FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e

RUN apk add --no-cache ca-certificates && \
    adduser -D -h /var/lib/sftp2s3 sftp2s3

WORKDIR /var/lib/sftp2s3

COPY --from=builder /src/sftp2s3 /usr/local/bin/sftp2s3

USER sftp2s3

EXPOSE 2222 2112

ENTRYPOINT ["/usr/local/bin/sftp2s3"]
CMD []
