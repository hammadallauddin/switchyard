# The admin console: a static build served by unprivileged nginx.
# Build from the repository root: docker build -f deploy/docker/console.Dockerfile .

FROM node:26-alpine AS build
WORKDIR /console
COPY web/console/package.json web/console/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY web/console/ ./
RUN npm run build

FROM nginx:1.30-alpine-slim AS run
# Take the base image's security fixes that have not reached the tag yet.
RUN apk upgrade --no-cache
COPY deploy/nginx/console.conf /etc/nginx/console.conf
COPY --from=build /console/dist /usr/share/nginx/html/console
USER nginx
EXPOSE 8081
ENTRYPOINT ["nginx", "-g", "daemon off;", "-c", "/etc/nginx/console.conf"]
