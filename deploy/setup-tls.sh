#!/usr/bin/env bash
# prepare_setup_tls <env_file> <address> <deploy_dir>
# Generates an ephemeral self-signed certificate for the remote installer when the
# operator has not configured a certificate pair or acknowledged a TLS proxy.
prepare_setup_tls() {
  local env_file="$1"
  local address="$2"
  local deploy_dir="$3"
  local cert_dir="$deploy_dir/secrets/setup"

  if [ -n "${ATRIUM_SETUP_TLS_CERT_FILE:-}" ] || [ -n "${ATRIUM_SETUP_TLS_KEY_FILE:-}" ]; then
    return 0
  fi
  if grep -q '^ATRIUM_SETUP_TLS_CERT_FILE=.' "$env_file" || grep -q '^ATRIUM_SETUP_TLS_KEY_FILE=.' "$env_file"; then
    return 0
  fi
  case "${ATRIUM_SETUP_TLS_REVERSE_PROXY:-}" in
    true|TRUE|1) return 0 ;;
  esac

  mkdir -p "$cert_dir"
  chmod 0755 "$cert_dir"
  if [ ! -s "$cert_dir/tls.crt" ] || [ ! -s "$cert_dir/tls.key" ]; then
    openssl req -x509 -newkey rsa:2048 -sha256 -nodes -days 30 \
      -keyout "$cert_dir/tls.key" -out "$cert_dir/tls.crt" \
      -subj "/CN=atrium-setup" \
      -addext "subjectAltName=IP:$address,DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1
  fi
  # The container runs as an unprivileged user; this key only protects the short-lived
  # installer endpoint and is replaced by the site certificate after deployment.
  chmod 0644 "$cert_dir/tls.crt" "$cert_dir/tls.key"
  {
    echo "ATRIUM_SETUP_TLS_CERT_FILE=/run/secrets/setup/tls.crt"
    echo "ATRIUM_SETUP_TLS_KEY_FILE=/run/secrets/setup/tls.key"
  } >> "$env_file"
}
