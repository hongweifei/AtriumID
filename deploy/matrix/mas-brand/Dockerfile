FROM golang:1.27-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY main.go config.go rewrite.go mapping.go script.go csp.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/mas-brand .

FROM alpine:3.22

RUN adduser -D -H -u 65532 atrium

COPY --from=build /out/mas-brand /usr/local/bin/mas-brand

USER 65532
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/mas-brand"]
