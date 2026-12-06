#!/usr/bin/env bash
set -euo pipefail

goos=$(go env GOOS)
goarch=$(go env GOARCH)
if [[ "$goos" != "linux" ]]; then
  exit 0
fi
if ! command -v objcopy >/dev/null 2>&1 || ! command -v objdump >/dev/null 2>&1; then
  echo "objcopy and objdump are required to prepare go-libsql for Go 1.26.11+" >&2
  exit 1
fi

# CI invokes this preparation before go test or go build on an empty module
# cache, so ensure the archive exists before resolving its module directory.
go mod download github.com/tursodatabase/go-libsql
driver_dir=$(go list -m -f '{{.Dir}}' github.com/tursodatabase/go-libsql)
archive_dir="$driver_dir/lib/${goos}_${goarch}"
archive="$archive_dir/libsql_experimental.a"
if [[ ! -f "$archive" ]]; then
  echo "unsupported go-libsql platform archive: ${goos}/${goarch}" >&2
  exit 1
fi

archive_headers=$(objdump -h "$archive")
if ! grep -Eq '\.(llvmbc|llvmcmd)' <<<"$archive_headers"; then
  exit 0
fi

chmod u+w "$archive_dir" "$archive"
objcopy --remove-section=.llvmbc --remove-section=.llvmcmd "$archive"
archive_headers=$(objdump -h "$archive")
if grep -Eq '\.(llvmbc|llvmcmd)' <<<"$archive_headers"; then
  echo "failed to remove LLVM metadata from go-libsql archive" >&2
  exit 1
fi
