#!/usr/bin/env bash
# 打发行包：把「一个可直接运行的目录」压成 zip。
#
# 为什么用脚本而不是手工 cp：发行包最怕"漏带一个文件导致对方跑不起来"，
# 也怕"顺手把生产数据/密钥带出去"。清单写死在这里，每次打包结果可复现。
set -euo pipefail
cd "$(cd "$(dirname "$0")" && pwd)"

VER="${1:-2.0.0}"
NAME="antifox-${VER}-linux-amd64"
OUT="dist/${NAME}"
ZIP="dist/${NAME}.zip"

info(){ printf '\033[36m[*]\033[0m %s\n' "$*"; }
die(){ printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

[ -f /tmp/pkg/antifox ] || die "找不到已构建的二进制 /tmp/pkg/antifox（先运行 go build ... -o /tmp/pkg/antifox）"

rm -rf "$OUT" "$ZIP"
mkdir -p "$OUT/data/xss"

info "① 主程序"
install -m 755 /tmp/pkg/antifox "$OUT/antifox"

info "② 配置模板（不含任何真实口令）"
cat > "$OUT/config.json.example" <<'JSON'
{
  "database": {
    "host": "127.0.0.1",
    "port": 5432,
    "user": "antifox",
    "password": "改成你的数据库口令",
    "dbname": "antifox",
    "sslmode": "disable"
  }
}
JSON

info "③ systemd 单元示例"
cat > "$OUT/antifox.service.example" <<'UNIT'
[Unit]
Description=AntiFox (AI autonomous pentest system)
After=network-online.target postgresql.service
Wants=network-online.target
Requires=postgresql.service

[Service]
Type=simple
User=root
# 改成实际解压目录
WorkingDirectory=/opt/antifox
ExecStart=/opt/antifox/antifox -addr 0.0.0.0:3001 -data /opt/antifox/data
Restart=always
RestartSec=5
# 一键升级后进程会以 75 退出并等待重启
RestartForceExitStatus=75
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
UNIT

info "④ XSS 扫描模块（工具驱动，不经过大模型）"
# 只带运行必需的文件：扫描器二进制、平台适配过的配置与字典、包装器脚本。
# 刻意排除：xscan.bak.*（旧版本备份）、2026*.md（历史扫描报告）、findings.jsonl/raw（结果数据）。
mkdir -p "$OUT/data/xss/bin" "$OUT/data/xss/xscan"
install -m 644 data/xss/README.md      "$OUT/data/xss/README.md"
install -m 755 data/xss/apply.py       "$OUT/data/xss/apply.py"
install -m 755 data/xss/bin/xss_scan.py       "$OUT/data/xss/bin/xss_scan.py"
install -m 755 data/xss/bin/install_xscan.sh  "$OUT/data/xss/bin/install_xscan.sh"
install -m 755 data/xss/bin/test_overrides.py "$OUT/data/xss/bin/test_overrides.py"
install -m 755 data/xss/xscan/xscan        "$OUT/data/xss/xscan/xscan"
install -m 644 data/xss/xscan/config.yaml  "$OUT/data/xss/xscan/config.yaml"
install -m 644 data/xss/xscan/dict         "$OUT/data/xss/xscan/dict"

info "⑤ 安装说明"
cp "发行包安装说明.md" "$OUT/安装说明.md"

info "⑥ 自检：不该出现的东西一个都不能有"
for bad in jwt.key config.json data/spaces data/transcripts data/traffic \
           data/reports data/skills data/backups; do
  if [ -e "$OUT/$bad" ]; then die "发行包里混入了 $bad（生产数据/密钥不允许带出）"; fi
done
if find "$OUT" -name '*.bak.*' -o -name 'job.json' -o -name 'findings.jsonl' | grep -q .; then
  die "发行包里混入了备份/结果文件"
fi

info "⑦ 打包"
( cd dist && zip -qr "$(basename "$ZIP")" "$NAME" )
SIZE=$(du -h "$ZIP" | cut -f1)
echo
echo "完成：$ZIP（$SIZE）"
echo "内容清单："
( cd "$OUT" && find . -type f | sort | sed 's|^\./|  |' )
