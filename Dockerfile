# syntax=docker/dockerfile:1
# The Switchyard image: the one binary in cmd/service.
#   docker build -t switchyard .
#   docker build --target tests .     (unit tests with the race detector)

ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/service ./cmd/service

# The golang image has a C compiler, so -race works here on any host.
FROM build AS tests
RUN CGO_ENABLED=1 go test -race -cover ./...

FROM gcr.io/distroless/static-debian12:nonroot AS run
WORKDIR /app
COPY --from=build /out/service /app/service
COPY resources/config/ /app/resources/config/
USER 1000:1000
ENTRYPOINT ["/app/service"]
