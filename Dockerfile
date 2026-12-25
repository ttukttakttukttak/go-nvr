FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS builder
ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src
COPY go.mod ./
COPY main.go ./
COPY internal ./internal
COPY web ./web

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/go-nvr .

FROM alpine:3.25

RUN apk add --no-cache ffmpeg tzdata

COPY --from=builder /out/go-nvr /usr/local/bin/go-nvr

EXPOSE 5000
ENTRYPOINT ["/usr/local/bin/go-nvr", "-config", "/config/config.json"]
