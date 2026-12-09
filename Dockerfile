FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /filament-inventory ./cmd/filament-inventory

FROM alpine:3.22
RUN adduser -D -u 1000 app && mkdir /data && chown app /data
USER app
COPY --from=build /filament-inventory /usr/local/bin/filament-inventory
ENV ADDR=:8080 DB_PATH=/data/filament.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["filament-inventory"]
