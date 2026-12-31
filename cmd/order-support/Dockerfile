FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY prompts ./prompts
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/order-support ./cmd/order-support

FROM scratch
ARG RELEASE=dev
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/order-support /order-support
COPY --from=build /src/prompts/order-support.prompt.md /app/prompts/order-support.prompt.md
USER 65532:65532
ENV PORT=8092
ENV METRICS_PORT=9092
ENV RELEASE=${RELEASE}
ENV MODEL_MODE=recorded
EXPOSE 8092
ENTRYPOINT ["/order-support"]
