# OnQ in a small image: the static binary on a base with CA certificates,
# time zone data and a non-root user, and no shell.
# The container listens on 0.0.0.0, so the web UI needs a password and onq
# refuses to start without one. Put it in a file only you can read:
#   install -m 0600 /dev/null onq.env
#   echo "ONQ_SECRET_WEB_PASSWORD=choose-a-long-password" >> onq.env
#   docker build -t onq .
#   docker run -d -p 127.0.0.1:8377:8377 -v onq-data:/data --env-file onq.env onq
# The password is never in the image.
# The default final image has no shell and no programs, so `command` steps
# find nothing to run. For those, build on a base that has them:
#   docker build --build-arg RUNTIME=alpine:3.22 -t onq .
# See "Running under Docker" in docs/INSTALL.md.
ARG RUNTIME=gcr.io/distroless/static-debian12:nonroot
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/onq ./cmd/onq
# An empty workflows folder, so serve starts on a new volume; the final stage
# gives it to the user the image runs as.
RUN mkdir -p /out/data/workflows

FROM ${RUNTIME}
COPY --from=build /out/onq /onq
COPY --from=build --chown=65532:65532 /out/data /data
# The licences, as the release archives carry them.
COPY LICENSE /licenses/LICENSE
COPY internal/web/static/fonts/OFL.txt /licenses/OFL-Geist.txt
COPY internal/web/static/icons/LICENSE /licenses/ISC-Lucide.txt
ENV ONQ_DATA=/data
VOLUME /data
WORKDIR /data
USER 65532:65532
EXPOSE 8377
# The image has no shell and no curl, so onq asks itself: healthcheck gets
# /healthz from the serve in this container (listen in config.yaml, or
# port 8377 on loopback) and exits 1 when it does not answer ok.
# If you serve on another port, pass it: onq healthcheck --listen 0.0.0.0:<port>.
HEALTHCHECK --interval=30s --timeout=10s --start-period=15s --retries=3 \
  CMD ["/onq", "healthcheck"]
ENTRYPOINT ["/onq"]
CMD ["serve", "--listen", "0.0.0.0:8377"]
