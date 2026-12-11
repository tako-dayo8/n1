FROM golang:1.27.5-bookworm AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 go build -trimpath -o /out/n1 ./cmd/n1

FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates libatomic1 \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -s /bin/bash tester \
    && mkdir -p /workspace \
    && chown tester:tester /workspace

COPY --from=builder /out/n1 /usr/local/bin/n1

USER tester
WORKDIR /workspace
ENV SHELL="/bin/bash"

CMD ["/bin/bash"]
