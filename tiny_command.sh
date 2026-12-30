#!/bin/bash
set -e

if [ $# -ne 2 ]; then
    echo "Usage: $0 <version> <commit>"
    exit 1
fi

version="$1"
commit="$2"

#
./scripts/make-latest-json.sh "${version}" --mac-only --web -n "${commit}"
