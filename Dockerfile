FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/api/ cmd/api/
COPY internal/shop/ internal/shop/
RUN CGO_ENABLED=0 go build -o /out/api ./cmd/api

FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/api /app/api
USER nobody
EXPOSE 8080
CMD ["/app/api"]
