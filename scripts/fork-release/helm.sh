#!/usr/bin/env bash
set -euo pipefail
archive=$1/helm.tgz
curl --retry 3 -fsSL https://get.helm.sh/helm-v3.18.4-linux-amd64.tar.gz -o "$archive"
echo "f8180838c23d7c7d797b208861fecb591d9ce1690d8704ed1e4cb8e2add966c1  $archive" | sha256sum -c -
tar -xzf "$archive" -C "$1" linux-amd64/helm
