# GT CORE gameserver — multi-stage build
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY vendor/ vendor/
COPY cmd/ cmd/
COPY config/ config/
COPY internal/ internal/
COPY webapp/ webapp/
RUN CGO_ENABLED=0 GOFLAGS=-mod=vendor go build -trimpath -ldflags="-s -w" -o /out/gameserver ./cmd/gameserver

FROM alpine:3.20
RUN adduser -D -u 10001 gt
COPY --from=build /out/gameserver /usr/local/bin/gameserver
USER gt
EXPOSE 8080/tcp 8080/udp
ENTRYPOINT ["gameserver"]
