# Multi-stage build producing all three binaries in one small image. The
# compose services share this image and differ only in the command they run.
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/backend ./cmd/backend \
 && CGO_ENABLED=0 go build -o /out/proxy   ./cmd/proxy \
 && CGO_ENABLED=0 go build -o /out/loadgen ./cmd/loadgen

FROM alpine:3.20
RUN apk add --no-cache ca-certificates curl
COPY --from=build /out/backend /usr/local/bin/backend
COPY --from=build /out/proxy   /usr/local/bin/proxy
COPY --from=build /out/loadgen /usr/local/bin/loadgen
