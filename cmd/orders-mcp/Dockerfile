FROM golang:1.26@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/orders-mcp ./cmd/orders-mcp

FROM scratch
ARG RELEASE=dev
COPY --from=build /out/orders-mcp /orders-mcp
USER 65532:65532
ENV PORT=8090
ENV METRICS_PORT=9090
ENV RELEASE=${RELEASE}
EXPOSE 8090
ENTRYPOINT ["/orders-mcp"]
