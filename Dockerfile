FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /filament-inventory ./cmd/filament-inventory

FROM alpine:3.22
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.title="filament-inventory" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.source="https://github.com/danotchuuy/filament-inventory"
# poppler-utils provides pdftotext, used to read uploaded invoice PDFs;
# ffmpeg turns the printer's camera stream into pictures a browser can show.
RUN apk add --no-cache poppler-utils ffmpeg && adduser -D -u 1000 app && mkdir /data && chown app /data
USER app
COPY --from=build /filament-inventory /usr/local/bin/filament-inventory
ENV ADDR=:8080 DB_PATH=/data/filament.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["filament-inventory"]
