# Web debugger: сборка из КОРНЯ репозитория — общая логика клиентов живёт в
# packages/ui-core (алиасы vite/tsconfig указывают на ../packages/ui-core/src
# относительно debugger), поэтому контекст должен включать packages/:
#   docker build -f debugger/Dockerfile --build-arg NPM_MAX_OLD_SPACE=2048 .
# (то же через docker-compose.dev.yml: context: ., dockerfile: debugger/Dockerfile).
FROM node:24-alpine AS build
# Vite/rollup hold the whole module graph in one Node heap: on a shared host
# cap it (default 4 GiB is plenty for this app; lower it with
# --build-arg NPM_MAX_OLD_SPACE=2048 when building next to a busy stack).
ARG NPM_MAX_OLD_SPACE=4096
ENV NODE_OPTIONS=--max-old-space-size=${NPM_MAX_OLD_SPACE}
WORKDIR /src
# npm cache mount (BuildKit): dependency installs reuse the downloaded tarball
# cache across builds instead of re-fetching every package. Ставятся оба
# пакета: debugger и packages/ui-core — tsc проверяет и общую базу, её типы
# (react, @mdxeditor) резолвятся из своего node_modules.
COPY debugger/package.json debugger/package-lock.json ./debugger/
COPY packages/ui-core/package.json packages/ui-core/package-lock.json ./packages/ui-core/
RUN --mount=type=cache,target=/root/.npm \
    npm --prefix packages/ui-core install --no-audit --no-fund && \
    npm --prefix debugger install --no-audit --no-fund
# Исходники — точечно и с раскладкой репозитория: без node_modules и dist
# из контекста, чтобы локальные артефакты не затирали установленные в образе.
COPY packages/ui-core/src ./packages/ui-core/src
COPY debugger/src ./debugger/src
COPY debugger/public ./debugger/public
COPY debugger/index.html debugger/vite.config.ts debugger/tsconfig.json debugger/tsconfig.app.json debugger/tsconfig.node.json ./debugger/
WORKDIR /src/debugger
RUN npm run build

FROM nginx:1.29-alpine
COPY debugger/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/debugger/dist /usr/share/nginx/html
EXPOSE 80
