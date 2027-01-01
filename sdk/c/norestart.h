/*
 * norestart.h — stb-style single-header C99/C++ client SDK for norestart (Protocol v1).
 *
 * Usage:
 *   #define NORESTART_IMPLEMENTATION
 *   #include "norestart.h"
 *
 *   static void on_event(const char *json_payload, void *user_data) {
 *       (void)user_data;
 *       printf("Reload without restart: %s\n", json_payload);
 *   }
 *
 *   norestart_config cfg = { .app = "my-c-app" };
 *   norestart_listen(&cfg, on_event, NULL);
 *
 * Supports POSIX Unix domain sockets (NORESTART_SOCKET) and TCP loopback (NORESTART_URL).
 * Windows note: WinSock2 transport is not yet implemented; define your own adapter or use
 * norestart run --restart on Windows targets.
 */

#ifndef NORESTART_H
#define NORESTART_H

#ifdef __cplusplus
extern "C" {
#endif

typedef void (*norestart_event_cb)(const char *json_payload, void *user_data);

typedef struct norestart_config {
    const char *app;          /* optional app filter (or NORESTART_APP) */
    const char *socket_path;  /* optional Unix socket path (or NORESTART_SOCKET) */
    const char *url;          /* optional TCP URL, default http://127.0.0.1:4747 */
    const char *token;        /* optional Bearer token (or NORESTART_TOKEN) */
    int max_events;           /* 0 = run forever; >0 = stop after N events */
} norestart_config;

/* Connects to the norestart bus and invokes cb for each received SSE data payload.
 * Returns 0 on clean exit (e.g. max_events reached or auth rejected with 204/401/403),
 * or -1 on unsupported platform / invalid arguments. */
int norestart_listen(const norestart_config *cfg, norestart_event_cb cb, void *user_data);

/* Sends a single v1 ACK status ("ok", "partial", "error", "restart_required").
 * Returns 0 on success, -1 on failure. */
int norestart_ack(const norestart_config *cfg, const char *status, const char *message);

#ifdef __cplusplus
}
#endif

#ifdef NORESTART_IMPLEMENTATION

#ifdef _WIN32
int norestart_listen(const norestart_config *cfg, norestart_event_cb cb, void *user_data) {
    (void)cfg; (void)cb; (void)user_data;
    /* WinSock2 transport is not yet implemented in norestart.h */
    return -1;
}
int norestart_ack(const norestart_config *cfg, const char *status, const char *message) {
    (void)cfg; (void)status; (void)message;
    return -1;
}
#else

#ifndef _POSIX_C_SOURCE
#define _POSIX_C_SOURCE 200112L
#endif

#include <arpa/inet.h>
#include <errno.h>
#include <netdb.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/types.h>
#include <sys/un.h>
#include <unistd.h>

static const char *nr_env_or(const char *val, const char *env_name, const char *fallback) {
    const char *e;
    if (val && val[0] != '\0') return val;
    e = getenv(env_name);
    if (e && e[0] != '\0') return e;
    return fallback;
}

static int nr_parse_tcp_url(const char *url, char *host, size_t host_len, char *port, size_t port_len) {
    const char *p = url;
    const char *colon;
    const char *slash;
    size_t hlen;
    if (strncmp(p, "http://", 7) == 0) p += 7;
    else if (strncmp(p, "https://", 8) == 0) p += 8;

    slash = strchr(p, '/');
    colon = strchr(p, ':');
    if (colon && (!slash || colon < slash)) {
        hlen = (size_t)(colon - p);
        if (hlen == 0 || hlen >= host_len) return -1;
        memcpy(host, p, hlen);
        host[hlen] = '\0';
        p = colon + 1;
        if (slash) {
            size_t plen = (size_t)(slash - p);
            if (plen == 0 || plen >= port_len) return -1;
            memcpy(port, p, plen);
            port[plen] = '\0';
        } else {
            snprintf(port, port_len, "%s", p);
        }
    } else {
        hlen = slash ? (size_t)(slash - p) : strlen(p);
        if (hlen == 0 || hlen >= host_len) return -1;
        memcpy(host, p, hlen);
        host[hlen] = '\0';
        snprintf(port, port_len, "80");
    }
    return 0;
}

static int nr_connect_unix(const char *sock_path) {
    int fd;
    struct sockaddr_un addr;
    if (!sock_path || sock_path[0] == '\0') return -1;
    if (strlen(sock_path) >= sizeof(addr.sun_path)) return -1;
    fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) return -1;
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    strcpy(addr.sun_path, sock_path);
    if (connect(fd, (struct sockaddr *)&addr, sizeof(addr)) != 0) {
        close(fd);
        return -1;
    }
    return fd;
}

static int nr_connect_tcp(const char *url, char *host_header, size_t hh_len) {
    char host[128];
    char port[16];
    struct addrinfo hints, *res = NULL, *it;
    int fd = -1;

    if (nr_parse_tcp_url(url, host, sizeof(host), port, sizeof(port)) != 0) return -1;
    snprintf(host_header, hh_len, "%s:%s", host, port);

    memset(&hints, 0, sizeof(hints));
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    if (getaddrinfo(host, port, &hints, &res) != 0) return -1;

    for (it = res; it != NULL; it = it->ai_next) {
        fd = socket(it->ai_family, it->ai_socktype, it->ai_protocol);
        if (fd < 0) continue;
        if (connect(fd, it->ai_addr, it->ai_addrlen) == 0) break;
        close(fd);
        fd = -1;
    }
    freeaddrinfo(res);
    return fd;
}

static int nr_open_socket(const norestart_config *cfg, char *host_header, size_t hh_len) {
    const char *sock = nr_env_or(cfg->socket_path, "NORESTART_SOCKET", "");
    const char *url = nr_env_or(cfg->url, "NORESTART_URL", "http://127.0.0.1:4747");
    int fd = -1;
    if (sock[0] != '\0') {
        fd = nr_connect_unix(sock);
        if (fd >= 0) {
            snprintf(host_header, hh_len, "localhost");
            return fd;
        }
    }
    return nr_connect_tcp(url, host_header, hh_len);
}

static int nr_write_all(int fd, const char *buf, size_t len) {
    size_t sent = 0;
    while (sent < len) {
        ssize_t n = write(fd, buf + sent, len - sent);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        sent += (size_t)n;
    }
    return 0;
}

int norestart_ack(const norestart_config *cfg, const char *status, const char *message) {
    char host_header[160];
    char body[1024];
    char req[1536];
    const char *app;
    const char *token;
    const char *st;
    const char *msg;
    int applied;
    int fd;
    int blen, rlen;

    if (!cfg) return -1;
    app = nr_env_or(cfg->app, "NORESTART_APP", "");
    token = nr_env_or(cfg->token, "NORESTART_TOKEN", "");
    st = (status && status[0] != '\0') ? status : "ok";
    msg = message ? message : "";
    applied = (strcmp(st, "ok") == 0);

    blen = snprintf(body, sizeof(body),
                    "{\"app\":\"%s\",\"applied\":%s,\"status\":\"%s\",\"message\":\"%s\"}",
                    app, applied ? "true" : "false", st, msg);
    if (blen < 0 || (size_t)blen >= sizeof(body)) return -1;

    fd = nr_open_socket(cfg, host_header, sizeof(host_header));
    if (fd < 0) return -1;
    if (token[0] != '\0') {
        rlen = snprintf(req, sizeof(req),
                        "POST /ack HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"
                        "Content-Length: %d\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n%s",
                        host_header, blen, token, body);
    } else {
        rlen = snprintf(req, sizeof(req),
                        "POST /ack HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"
                        "Content-Length: %d\r\nConnection: close\r\n\r\n%s",
                        host_header, blen, body);
    }
    if (rlen < 0 || (size_t)rlen >= sizeof(req)) {
        close(fd);
        return -1;
    }
    blen = nr_write_all(fd, req, (size_t)rlen);
    close(fd);
    return blen;
}

int norestart_listen(const norestart_config *cfg, norestart_event_cb cb, void *user_data) {
    char host_header[160];
    char req[1024];
    char line[8192];
    const char *app;
    const char *token;
    unsigned long long last_id = 0;
    int events_seen = 0;
    int backoff_sec = 1;

    if (!cfg || !cb) return -1;
    app = nr_env_or(cfg->app, "NORESTART_APP", "");
    token = nr_env_or(cfg->token, "NORESTART_TOKEN", "");

    for (;;) {
        int fd = nr_open_socket(cfg, host_header, sizeof(host_header));
        if (fd < 0) {
            sleep((unsigned int)backoff_sec);
            if (backoff_sec < 15) backoff_sec *= 2;
            continue;
        }

        {
            int rlen;
            char id_hdr[64];
            char auth_hdr[320];
            id_hdr[0] = '\0';
            auth_hdr[0] = '\0';
            if (last_id > 0) snprintf(id_hdr, sizeof(id_hdr), "Last-Event-ID: %llu\r\n", last_id);
            if (token[0] != '\0') snprintf(auth_hdr, sizeof(auth_hdr), "Authorization: Bearer %s\r\n", token);
            rlen = snprintf(req, sizeof(req),
                            "GET /events?app=%s HTTP/1.1\r\nHost: %s\r\nAccept: text/event-stream\r\n"
                            "%s%sConnection: keep-alive\r\n\r\n",
                            app, host_header, auth_hdr, id_hdr);
            if (rlen < 0 || (size_t)rlen >= sizeof(req) || nr_write_all(fd, req, (size_t)rlen) != 0) {
                close(fd);
                sleep((unsigned int)backoff_sec);
                if (backoff_sec < 15) backoff_sec *= 2;
                continue;
            }
        }

        {
            FILE *fp = fdopen(fd, "r");
            int first_line = 1;
            int rejected = 0;
            if (!fp) {
                close(fd);
                sleep((unsigned int)backoff_sec);
                if (backoff_sec < 15) backoff_sec *= 2;
                continue;
            }
            while (fgets(line, (int)sizeof(line), fp) != NULL) {
                size_t len = strlen(line);
                while (len > 0 && (line[len - 1] == '\n' || line[len - 1] == '\r')) {
                    line[--len] = '\0';
                }
                if (first_line) {
                    first_line = 0;
                    if (strstr(line, " 204 ") || strstr(line, " 401 ") || strstr(line, " 403 ")) {
                        rejected = 1;
                        break;
                    }
                    backoff_sec = 1;
                    continue;
                }
                if (strncmp(line, "id: ", 4) == 0) {
                    unsigned long long id = strtoull(line + 4, NULL, 10);
                    if (id > last_id) last_id = id;
                } else if (strncmp(line, "data: ", 6) == 0) {
                    cb(line + 6, user_data);
                    (void)norestart_ack(cfg, "ok", "applied");
                    events_seen++;
                    if (cfg->max_events > 0 && events_seen >= cfg->max_events) {
                        fclose(fp);
                        return 0;
                    }
                }
            }
            fclose(fp);
            if (rejected) return 0;
        }

        sleep((unsigned int)backoff_sec);
        if (backoff_sec < 15) backoff_sec *= 2;
    }
}

#endif /* _WIN32 */
#endif /* NORESTART_IMPLEMENTATION */
#endif /* NORESTART_H */
