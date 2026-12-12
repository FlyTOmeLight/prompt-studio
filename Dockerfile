FROM golang:1.27.1-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
COPY pkg/promptspec/go.mod pkg/promptspec/go.sum ./pkg/promptspec/
RUN go mod download

COPY cmd ./cmd
COPY conf ./conf
COPY internal ./internal
COPY pkg ./pkg
COPY sdk ./sdk
COPY service ./service

RUN CGO_ENABLED=0 go build -tags=nomsgpack -trimpath -ldflags='-s -w' -o /prompt-studio ./cmd/server

FROM scratch
COPY --from=build /prompt-studio /prompt-studio
COPY --from=build /src/conf/server/config.toml /conf/server/config.toml
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
USER 65532:65532
ENV GIN_MODE=release
EXPOSE 18081 18082
ENTRYPOINT ["/prompt-studio"]
