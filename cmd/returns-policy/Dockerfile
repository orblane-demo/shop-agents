FROM golang:1.26@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY prompts ./prompts
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/returns-policy ./cmd/returns-policy

FROM scratch
ARG RELEASE=dev
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/returns-policy /returns-policy
COPY --from=build /src/prompts/returns-policy.prompt.md /app/prompts/returns-policy.prompt.md
USER 65532:65532
ENV PORT=8091
ENV METRICS_PORT=9091
ENV RELEASE=${RELEASE}
ENV MODEL_MODE=recorded
EXPOSE 8091
ENTRYPOINT ["/returns-policy"]
