FROM rust:1.100-bookworm AS build
WORKDIR /src
COPY archiver/Cargo.toml archiver/Cargo.lock ./
RUN mkdir src && echo 'fn main() {}' > src/main.rs && cargo build --release && rm -rf src
COPY archiver/src ./src
RUN touch src/main.rs && cargo build --release

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /src/target/release/atrium-archiver /usr/local/bin/atrium-archiver
RUN useradd --system --uid 10001 archiver && mkdir -p /var/lib/atrium-archiver && chown archiver /var/lib/atrium-archiver
USER archiver
ENTRYPOINT ["/usr/local/bin/atrium-archiver"]
