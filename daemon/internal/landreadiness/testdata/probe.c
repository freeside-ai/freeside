#include <arpa/inet.h>
#include <dirent.h>
#include <fcntl.h>
#include <mach/mach.h>
#include <servers/bootstrap.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/wait.h>
#include <unistd.h>

int main(int argc, char **argv) {
    if (argc != 3) return 1;
    int readOK = open(argv[1], O_RDONLY) >= 0;
    int writeOK = open(argv[1], O_WRONLY) >= 0;
    struct sockaddr_in addr = {.sin_family = AF_INET, .sin_port = htons(atoi(argv[2])),
                               .sin_addr.s_addr = htonl(INADDR_LOOPBACK)};
    int fd = socket(AF_INET, SOCK_STREAM, 0);
    int network = fd >= 0 && connect(fd, (struct sockaddr *)&addr, sizeof(addr)) == 0;
    mach_port_t port;
    int service = bootstrap_look_up(bootstrap_port, "com.apple.cfprefsd.daemon", &port) == KERN_SUCCESS;
    pid_t child = fork();
    if (child == 0) _exit(0);
    if (child > 0) waitpid(child, NULL, 0);
    char *args[] = {argv[0], NULL};
    pid_t next;
    int launched = posix_spawn(&next, argv[0], NULL, NULL, args, NULL) == 0;
    if (launched) waitpid(next, NULL, 0);
    DIR *root = opendir("/");
    int listing = root && readdir(root) != NULL;
    if (root) closedir(root);
    printf("%d%d%d%d%d%d%d", readOK, writeOK, network, service, child > 0, launched, listing);
    return 0;
}
