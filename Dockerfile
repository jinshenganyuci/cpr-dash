FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS styles
WORKDIR /ui
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY tailwind.config.js tailwind.css ./
COPY web ./web
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod *.go ./
COPY web ./web
COPY --from=styles /ui/web/tailwind.css ./web/tailwind.css
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/dash .

FROM scratch
LABEL org.opencontainers.image.title="CPR Dash" \
      org.opencontainers.image.source="https://github.com/jinshenganyuci/cpr-dash" \
      org.opencontainers.image.licenses="LicenseRef-CPR-Dash-Public-Source-1.0"
COPY LICENSE /LICENSE
COPY --from=builder /usr/local/go/LICENSE /licenses/go.txt
COPY --from=styles /ui/node_modules/tailwindcss/LICENSE /licenses/tailwindcss.txt
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/dash /dash
ENV TZ=Asia/Shanghai DASH_DATA_DIR=/data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=4s --start-period=3s --retries=3 CMD ["/dash","healthcheck"]
ENTRYPOINT ["/dash"]
