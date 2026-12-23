# The admin console: a static build served by unprivileged nginx.
# Build from the repository root: docker build -f deploy/docker/console.Dockerfile .

FROM node:24-alpine AS build
WORKDIR /console
COPY web/console/package.json web/console/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/console/ ./
RUN npm run build

FROM nginx:1.30-alpine-slim AS run
COPY deploy/nginx/console.conf /etc/nginx/console.conf
COPY --from=build /console/dist /usr/share/nginx/html/console
USER nginx
EXPOSE 8081
ENTRYPOINT ["nginx", "-g", "daemon off;", "-c", "/etc/nginx/console.conf"]
