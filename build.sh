#!/bin/sh
# Builds the Docker images of wdd, tagged with their version and latest.
#   ./build.sh               the server (Dockerfile)
#   ./build.sh client        the client (Dockerfile.client)
#   ./build.sh all           both
#   ./build.sh ... --push    then sends them to the registry
# REGISTRY changes the registry or namespace (default himred, on Docker Hub).
set -eu
cd "$(dirname "$0")"

registry=${REGISTRY:-himred}
what=server
push=0
for a in "$@"; do
    case "$a" in
        server|client|all) what=$a ;;
        --push) push=1 ;;
        -h|--help) sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
        *) echo "build.sh: unknown argument: $a" >&2; exit 2 ;;
    esac
done

# the version written in the code
version_of() {
    sed -n 's/^[[:space:]]*\(const \)\{0,1\}version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\2/p' "$1" | head -n 1
}

if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
    echo "build.sh: warning: uncommitted changes, the image will not match a commit" >&2
fi

build() { # name dockerfile version
    [ -n "$3" ] || { echo "build.sh: no version found for $1" >&2; exit 1; }
    case "$3" in *-dev) echo "build.sh: warning: $1 $3 is a development version" >&2 ;; esac
    echo "== $registry/$1:$3"
    docker build -f "$2" -t "$registry/$1:$3" -t "$registry/$1:latest" .
    if [ "$push" = 1 ]; then
        docker push "$registry/$1:$3"
        docker push "$registry/$1:latest"
    fi
}

case "$what" in
    server|all) build wdd Dockerfile "$(version_of main.go)" ;;
esac
case "$what" in
    client|all) build wdd-client Dockerfile.client "$(version_of cmd/wdd-client/main.go)" ;;
esac
