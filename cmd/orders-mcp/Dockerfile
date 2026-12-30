FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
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
