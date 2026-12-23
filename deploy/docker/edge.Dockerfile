# The edge (deploy/compose.yaml): nginx with the base image's security fixes
# that have not reached the tag yet. Its config is mounted from deploy/nginx/.
FROM nginx:1.30-alpine-slim
RUN apk upgrade --no-cache
USER nginx
EXPOSE 8080 8443
ENTRYPOINT ["nginx", "-g", "daemon off;", "-c", "/etc/nginx/edge.conf"]
