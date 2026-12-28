# syntax=docker/dockerfile:1
# The built dashboard and the reverse proxy in front of everything.
#   docker build -f deploy/web.Dockerfile .
FROM node:26-alpine AS build
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM caddy:2-alpine
COPY deploy/Caddyfile /etc/caddy/Caddyfile
COPY --from=build /web/dist /srv
