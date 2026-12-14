FROM node:24-alpine AS build
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
# The Vite base is relative, so the output works under any URL prefix.
# Never bake config.js into the image: production always mounts it at runtime.
RUN npm run build && rm -f dist/config.js

FROM nginx:1.29-alpine
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/dist /usr/share/nginx/html
EXPOSE 8080
