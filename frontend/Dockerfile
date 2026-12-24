FROM node:24 AS builder

WORKDIR /app

COPY ./package*.json ./

RUN npm ci

COPY . .

# Vite reads VITE_* env vars at build-time
ARG VITE_API_URL=/api
ENV VITE_API_URL=${VITE_API_URL}
ARG VITE_TURNSTILE_SITE_KEY
ENV VITE_TURNSTILE_SITE_KEY=${VITE_TURNSTILE_SITE_KEY}
ENV REQUIRE_PRODUCTION_TURNSTILE=1

RUN node scripts/assert-turnstile-site-key.mjs && npm run build

FROM alpine:3.20

WORKDIR /app

COPY --from=builder /app/dist ./dist

CMD ["sh", "-c", "cp -rp /app/dist/. /app/staticfiles/ && tail -f /dev/null"]

