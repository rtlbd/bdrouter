# Development server of the customer console (Vite). The build context is the repository root:
#   docker build -f deploy/docker/web.Dockerfile .
# There is no image that serves the static build yet: it needs a web server, which is chosen
# together with the hosting target (OD-11).

FROM node:22-alpine@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400
# Corepack installs the pnpm version of package.json and checks its hash.
RUN corepack enable && install -d -o node -g node /app
USER node
WORKDIR /app
COPY --chown=node:node package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY --chown=node:node apps/web/package.json apps/web/
RUN pnpm install --frozen-lockfile --filter @bdrouter/web
COPY --chown=node:node tsconfig.base.json ./
COPY --chown=node:node apps/web apps/web

WORKDIR /app/apps/web
EXPOSE 5173
# Vite is started directly, so it receives the stop signal. The default of Vite, the loopback
# interface, cannot be published by a container.
CMD ["node_modules/.bin/vite", "--host", "0.0.0.0"]
