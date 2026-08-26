FROM m.daocloud.io/docker.io/golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
RUN go mod tidy
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/nas-monitor ./cmd/nas-monitor

FROM m.daocloud.io/gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/nas-monitor /nas-monitor
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/nas-monitor"]
