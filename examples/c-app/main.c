#define _POSIX_C_SOURCE 200112L
#include <stdio.h>
#define NORESTART_IMPLEMENTATION
#include "../../sdk/c/norestart.h"

static void on_event(const char *json_payload, void *user_data) {
    (void)user_data;
    printf("[c-app] hot reload: %s\n", json_payload);
    fflush(stdout);
}

int main(void) {
    norestart_config cfg = { .app = "c-app" };
    printf("c-app listening for norestart events (Ctrl+C to stop)\n");
    return norestart_listen(&cfg, on_event, NULL);
}
