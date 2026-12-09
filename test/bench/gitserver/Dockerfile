FROM alpine:3.22

# The git-daemon package contains git http-backend.
RUN apk add --no-cache git git-daemon
COPY gitserver /usr/local/bin/gitserver

ENTRYPOINT ["/usr/local/bin/gitserver"]
