FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /kshell ./cmd/kshell

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git less openssl procps tini \
 && rm -rf /var/lib/apt/lists/*
# omp 的安装脚本会核对发布签名和 SHA-256
ARG OMP_VERSION=v19.8.12
RUN curl -fsSL https://omp.sh/install -o /tmp/omp-install.sh \
 && HOME=/tmp/omp-home PI_INSTALL_DIR=/usr/local/bin sh /tmp/omp-install.sh --binary --ref "$OMP_VERSION" \
 && rm -rf /tmp/omp-install.sh /tmp/omp-home
COPY --from=build /kshell /usr/local/bin/kshell
# 数据库、密钥、omp 的登录信息和对话都在 /data
ENV HOME=/data LANG=C.UTF-8
WORKDIR /data
VOLUME /data
EXPOSE 8096
ENTRYPOINT ["tini", "--", "kshell", "-data", "/data"]
CMD ["-addr", "0.0.0.0:8096"]
