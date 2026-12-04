FROM alpine:3.22

# git-daemon carries git http-backend.
RUN apk add --no-cache git git-daemon
COPY gitserver /usr/local/bin/gitserver

ENTRYPOINT ["/usr/local/bin/gitserver"]
