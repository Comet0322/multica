#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p tools/{bin,packs}
cd tools
for pack in default dockerfile golang secrets security-audit typescript; do
    curl --retry 3 -fsSL "https://semgrep.dev/c/p/$pack" -o "packs/$pack.yaml"
done
sha256sum -c "$here/packs.sha256"
rules() {
    git init -q "$1"
    git -C "$1" fetch -q --no-tags --depth=1 "$2" "$3"
    git -C "$1" checkout -q --detach "$3"
}
rules signature-base https://github.com/Neo23x0/signature-base.git 1e703c529e2cad86c564aed3b973f7b5ffcdcc32
rules sast-rules https://gitlab.com/gitlab-org/security-products/sast-rules.git 33f1b38cd66c74655cf5b12fc0e3dec303804fb9
python3 -m venv semgrep-venv
semgrep-venv/bin/pip install -q semgrep==1.189.0
python3 -m venv yara-venv
yara-venv/bin/pip install -q yara-python==4.5.4
export GOBIN=$PWD/bin GOTOOLCHAIN=go1.27.1
go install github.com/securego/gosec/v2/cmd/gosec@v2.29.0 || GODEBUG=http2client=0 go install github.com/securego/gosec/v2/cmd/gosec@v2.29.0
go install golang.org/x/vuln/cmd/govulncheck@v1.9.0 || GODEBUG=http2client=0 go install golang.org/x/vuln/cmd/govulncheck@v1.9.0
