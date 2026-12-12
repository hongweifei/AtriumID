FROM golang:1.27-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/identityd ./cmd/identityd \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/syncsd ./cmd/syncsd

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/identityd /usr/local/bin/identityd
COPY --from=build /out/syncsd /usr/local/bin/syncsd
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/identityd"]
