# Sandbox image for the OMA runtime: Claude Code over ACP, OMA's trusted
# launcher and bundled Work runner (both root-owned), and a system git
# configuration that sends the company Git host through the git gateway.
# up.sh copies managed-launcher.mjs and node-work-item-cli.js from the OMA
# checkout into the build context.
FROM node:22-slim
# procps: Claude Code stops a running Bash tool by walking its process tree
# with ps (a user.interrupt during a tool would leave the tool running).
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates procps \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g @agentclientprotocol/claude-agent-acp@0.94.0 && npm cache clean --force
COPY --chown=0:0 managed-launcher.mjs /opt/oma-managed/launcher.mjs
COPY --chown=0:0 node-work-item-cli.js /opt/oma-managed/worker/node-work-item-cli.js
# COPY --chmod would give the parent directories the file's mode, which a
# non-root user cannot traverse; set modes explicitly.
RUN chmod 0755 /opt/oma-managed /opt/oma-managed/worker /opt/oma-managed/launcher.mjs \
 && chmod 0644 /opt/oma-managed/worker/node-work-item-cli.js
ARG GIT_GATEWAY_URL
ARG GIT_HOST
RUN test -n "$GIT_GATEWAY_URL" && test -n "$GIT_HOST" \
 && git config --system url."$GIT_GATEWAY_URL/$GIT_HOST/".insteadOf "http://$GIT_HOST/" \
 && git config --system credential.helper "" \
 && git config --system core.askPass /bin/false
