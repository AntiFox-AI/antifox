# Anti-pot MCP runtime image: MCP servers run inside the isolated per-task sandbox.
#
# For an anti-pot task, AntiFox runs each stdio MCP server as a one-shot container that
# JOINS the task's gateway network namespace (egress L3-locked like the worker) with a
# memory/pids cap — so the MCP (chromium, file tools) cannot reach an unknown C2 by any
# protocol nor exhaust host memory. The egress-locked netns has no npm/pip, so every MCP
# server MUST be preinstalled here (the image is the authority; the task/LLM cannot change
# it — set `antipot_mcp_image` to this tag).
#
# Build (mirrors default to CN for our ops; override the ARGs for other networks):
#   docker build -t antifox-mcp-browser:local deploy/mcp
# Then set the platform setting:  antipot_mcp_image = antifox-mcp-browser:local
#
# Preinstalled: @playwright/mcp (+ chromium) and @modelcontextprotocol/server-filesystem.
# The npx shim maps the host `npx @pkg ...` command to the preinstalled bin offline, and
# for the browser MCP forces --no-sandbox (chromium runs as root in a cap-dropped
# container) + re-points --proxy-server at the container-reachable MITM proxy.
FROM node:22-slim

ARG NPM_REGISTRY=https://registry.npmmirror.com
ARG PW_DOWNLOAD_HOST=https://cdn.npmmirror.com/binaries/playwright
ARG APT_MIRROR=mirrors.ustc.edu.cn
ENV PLAYWRIGHT_DOWNLOAD_HOST=${PW_DOWNLOAD_HOST}

RUN set -eux; \
    # PW_DOWNLOAD_HOST 置空（如海外 CI）时去掉该变量，让 Playwright 使用默认下载地址
    if [ -z "${PW_DOWNLOAD_HOST}" ]; then unset PLAYWRIGHT_DOWNLOAD_HOST; fi; \
    if [ -n "${APT_MIRROR}" ]; then \
      sed -i "s|deb.debian.org|${APT_MIRROR}|g; s|security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi; \
    npm config set registry "${NPM_REGISTRY}"; \
    npm install -g @playwright/mcp@latest @modelcontextprotocol/server-filesystem@latest; \
    npx --yes playwright install --with-deps chromium; \
    npm cache clean --force

COPY npx-offline /usr/local/bin/npx
RUN chmod +x /usr/local/bin/npx
