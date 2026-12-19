# AntiFox anti-counter-exploitation ("反pot") sandbox image.
#
# One image serves BOTH roles of the sealed sandbox:
#   - the SANDBOX container: runs the agent's shell commands (needs a pentest toolkit
#     so the agent never has to fetch tools at runtime — which is itself an attack
#     surface, e.g. a malicious pip/package honeypot);
#   - the GATEWAY sidecar: needs `iptables` to pin egress to the authorized scope.
#
# The MITM CA is NOT baked in — AntiFox copies it into each task's scratch dir at
# runtime, so this image stays generic and reusable across deployments.
#
# Build/push (CI): ghcr.io/antifox-ai/antifox-kali:latest
FROM kalilinux/kali-rolling

ENV DEBIAN_FRONTEND=noninteractive

# Pin ONE reliable Kali mirror + retries. The base image ships the http.kali.org
# redirector (in sources.list AND sources.list.d/) which rotates across mirrors,
# some of which constrained/CN egress can't resolve or stalls on — intermittently
# breaking the build. We clear ALL existing sources and pin a single mirror.
# Override at build time with --build-arg KALI_MIRROR=... for a faster one.
ARG KALI_MIRROR=http://mirrors.ustc.edu.cn/kali
RUN rm -f /etc/apt/sources.list.d/* \
    && echo "deb ${KALI_MIRROR} kali-rolling main contrib non-free non-free-firmware" > /etc/apt/sources.list \
    && printf 'Acquire::Retries "8";\nAcquire::http::Timeout "30";\n' > /etc/apt/apt.conf.d/80retries

# Curated pentest toolkit (web + network) + iptables (gateway) + base utilities.
# Kept to a practical set rather than the full kali-linux-headless metapackage to
# keep the image pullable; extend here as needed.
RUN apt-get update && apt-get install -y --no-install-recommends \
      iptables \
      ca-certificates \
      curl wget \
      nmap \
      sqlmap \
      nikto \
      whatweb \
      gobuster \
      dirb \
      hydra \
      netcat-traditional \
      dnsutils \
      iputils-ping \
      openssl \
      jq \
      git \
      python3 python3-pip python3-requests \
      ruby \
    && rm -rf /var/lib/apt/lists/*

# A predictable default; AntiFox overrides the entrypoint (sleep for the sandbox,
# sh for the gateway firewall script), so this is just a sane fallback.
WORKDIR /work
CMD ["/bin/bash"]
