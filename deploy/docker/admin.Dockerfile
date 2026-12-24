# Development server of the staff console (Vite). The build context is the repository root:
#   docker build -f deploy/docker/admin.Dockerfile .
# There is no image that serves the static build yet: it needs a web server, which is chosen
# together with the hosting target (OD-11).

FROM node:22-alpine@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400
# Corepack installs the pnpm version of package.json and checks its hash.
RUN corepack enable && install -d -o node -g node /app
USER node
WORKDIR /app
COPY --chown=node:node package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY --chown=node:node apps/admin/package.json apps/admin/
COPY --chown=node:node packages/api-client/package.json packages/api-client/
# The dots add the packages of this workspace that the console uses.
RUN pnpm install --frozen-lockfile --filter @bdrouter/admin...
COPY --chown=node:node tsconfig.base.json ./
COPY --chown=node:node packages/api-client packages/api-client
COPY --chown=node:node apps/admin apps/admin

WORKDIR /app/apps/admin
EXPOSE 5174
# Vite is started directly, so it receives the stop signal. The default of Vite, the loopback
# interface, cannot be published by a container.
CMD ["node_modules/.bin/vite", "--host", "0.0.0.0"]
