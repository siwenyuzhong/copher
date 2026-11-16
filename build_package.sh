#!/bin/bash

if [ $# -lt 2 ]; then
    echo "用法: $0 <版本号> <版本说明>"
    echo "示例: $0 1.0.1 \"修复若干已知问题\""
    exit 1
fi

version="$1"
note="$2"

./scripts/make-latest-json.sh "$version" -n "$note"
