/* berth sudo: a sudo that needs no setuid bit. It carries file capabilities (cap_setuid, cap_setgid) that an init container sets only when the
 * lease is allowed to have sudo; without them setresuid fails, so the capability on this file IS the policy. */
#define _GNU_SOURCE
#include <errno.h>
#include <grp.h>
#include <pwd.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

int main(int argc, char **argv) {
	const char *user = NULL;
	int i = 1, login = 0;
	for (; i < argc && argv[i][0] == '-'; i++) {
		if (!strcmp(argv[i], "--")) { i++; break; }
		else if (!strcmp(argv[i], "-u") && i + 1 < argc) user = argv[++i];
		else if (!strcmp(argv[i], "-i") || !strcmp(argv[i], "-s")) login = 1;
		else if (!strcmp(argv[i], "-n") || !strcmp(argv[i], "-E") || !strcmp(argv[i], "-S") || !strcmp(argv[i], "-H")) continue;
		else { fprintf(stderr, "sudo: unsupported option %s\n", argv[i]); return 1; }
	}
	uid_t uid = 0; gid_t gid = 0; const char *home = "/root";
	if (user) {
		struct passwd *p = getpwnam(user);
		if (!p) { fprintf(stderr, "sudo: unknown user %s\n", user); return 1; }
		uid = p->pw_uid; gid = p->pw_gid; home = p->pw_dir;
	} else {
		struct passwd *p = getpwuid(0);
		if (p) home = p->pw_dir;
	}
	if (setgroups(0, NULL) < 0 || setresgid(gid, gid, gid) < 0 || setresuid(uid, uid, uid) < 0) {
		fprintf(stderr, "sudo: not allowed in this lease (%s)\n", strerror(errno));
		return 1;
	}
	setenv("HOME", home, 1);
	setenv("USER", user ? user : "root", 1);
	setenv("LOGNAME", user ? user : "root", 1);
	if (i >= argc || login) {
		const char *sh = getenv("SHELL"); if (!sh || !*sh) sh = "/bin/sh";
		if (i >= argc) { execlp(sh, sh, (char *)NULL); }
		else { execlp(sh, sh, "-c", argv[i], (char *)NULL); }
	} else {
		execvp(argv[i], argv + i);
	}
	fprintf(stderr, "sudo: %s: %s\n", i < argc ? argv[i] : "shell", strerror(errno));
	return 127;
}
