#include <errno.h>
#include <fcntl.h>
#include <mach/mach.h>
#include <netinet/in.h>
#include <sandbox.h>
#include <servers/bootstrap.h>
#include <stdio.h>
#include <sys/socket.h>
#include <sys/wait.h>
#include <unistd.h>

int main(int argc, char **argv) {
    mach_port_t port, found;
    char service[128];
    snprintf(service, sizeof(service), "local.freeside.projection.%d", getpid());
    char profile[4096] = {0};
    if (argc != 2 || fread(profile, 1, sizeof(profile), stdin) == sizeof(profile) || !feof(stdin) ||
        mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &port) ||
        mach_port_insert_right(mach_task_self(), port, port, MACH_MSG_TYPE_MAKE_SEND) ||
        bootstrap_register(bootstrap_port, service, port) ||
        bootstrap_look_up(bootstrap_port, service, &found)) return 1;
    int file = open(argv[1], O_RDWR);
    int net = socket(AF_INET, SOCK_STREAM, 0);
    int listener = socket(AF_INET, SOCK_STREAM, 0);
    struct sockaddr_in addr = {.sin_family = AF_INET, .sin_addr.s_addr = htonl(INADDR_LOOPBACK)};
    socklen_t len = sizeof(addr);
    if (file < 0 || net < 0 || close(file) || listener < 0 ||
        bind(listener, (struct sockaddr *)&addr, len) || listen(listener, 2) ||
        getsockname(listener, (struct sockaddr *)&addr, &len) ||
        connect(net, (struct sockaddr *)&addr, len) || close(net)) return 2;
    net = socket(AF_INET, SOCK_STREAM, 0);
    if (net < 0) return 2;
    pid_t child = fork();
    if (child == 0) {
        execl("/usr/bin/awk", "awk", "BEGIN {exit 0}", NULL);
        _exit(99);
    }
    int status;
    if (child < 0 || waitpid(child, &status, 0) != child || status != 0) return 3;
    char *error = NULL;
    if (sandbox_init(profile, 0, &error)) return 4;
    if (open(argv[1], O_RDONLY) != -1 || errno != EPERM) return 5;
    if (open(argv[1], O_WRONLY) != -1 || errno != EPERM) return 6;
    if (connect(net, (struct sockaddr *)&addr, len) != -1 || errno != EPERM) return 7;
    if (bootstrap_look_up(bootstrap_port, service, &found) != BOOTSTRAP_NOT_PRIVILEGED) return 8;
    if (fork() != -1 || errno != EPERM) return 9;
    execl("/usr/bin/awk", "awk", "BEGIN {exit 98}", NULL);
    if (errno != EPERM) return 10;
    puts("denied");
    return 0;
}
