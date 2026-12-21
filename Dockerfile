# syntax=docker/dockerfile:1
# One image recipe for every Go service; SERVICE picks the binary in cmd/.
#   docker build --build-arg SERVICE=mockllm -t switchyard-mockllm .
#   docker build --target tests .     (unit tests with the race detector)

ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE
RUN test -n "${SERVICE}" || (echo "build with --build-arg SERVICE=<cmd name>" && exit 1)
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/service "./cmd/${SERVICE}"

# The golang image has a C compiler, so -race works here on any host.
FROM build AS tests
RUN CGO_ENABLED=1 go test -race -cover ./...

FROM gcr.io/distroless/static-debian12:nonroot AS run
ARG SERVICE
WORKDIR /app
COPY --from=build /out/service /app/service
COPY resources/configs/${SERVICE}/ /app/resources/configs/${SERVICE}/
ENV PROFILE=docker
USER 1000:1000
ENTRYPOINT ["/app/service"]
