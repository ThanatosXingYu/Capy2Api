FROM node:22-alpine AS frontend
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM golang:1.22-alpine AS backend
WORKDIR /src
ARG VERSION=dev
COPY go.mod go.sum ./
COPY main.go ./
COPY internal ./internal
COPY --from=frontend /src/frontend/dist ./frontend/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/capy2api .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S capy2api \
    && adduser -S -G capy2api capy2api \
    && mkdir -p /data \
    && chown capy2api:capy2api /data
COPY --from=backend /out/capy2api /usr/local/bin/capy2api
WORKDIR /data
USER capy2api
ENV CAPY2API_CONFIG=/data/config.json \
    TZ=Asia/Shanghai
EXPOSE 9487
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/capy2api"]
