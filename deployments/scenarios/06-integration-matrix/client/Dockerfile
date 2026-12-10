# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/client .

FROM alpine:3.22
COPY --from=build /out/client /client
ENTRYPOINT ["/client"]
