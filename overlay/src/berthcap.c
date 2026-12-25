/* berthcap set TEXT FILE | get FILE : file capabilities without libcap-utils (static, runs in any image's init container). */
#include <stdio.h>
#include <string.h>
#include <sys/capability.h>
int main(int c, char **v) {
	if (c == 4 && !strcmp(v[1], "set")) {
		cap_t caps = cap_from_text(v[2]);
		if (!caps) { perror("cap_from_text"); return 2; }
		if (cap_set_file(v[3], caps)) { perror("cap_set_file"); return 1; }
		return 0;
	}
	if (c == 3 && !strcmp(v[1], "get")) {
		cap_t caps = cap_get_file(v[2]);
		if (!caps) { printf("%s: (none)\n", v[2]); return 0; }
		char *t = cap_to_text(caps, NULL); printf("%s: %s\n", v[2], t); return 0;
	}
	fprintf(stderr, "usage: berthcap set TEXT FILE | get FILE\n"); return 2;
}
