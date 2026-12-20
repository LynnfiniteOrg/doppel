// doppel's native shim: a preload library (LD_PRELOAD on Linux, DYLD_INSERT_LIBRARIES on macOS)
// that gives any dynamically linked process the fixed time in DOPPEL_CLOCK. It reaches what the
// language shims can't, such as native engines inside Node and the Postgres server.
//
// Only the wall clock is fixed: CLOCK_REALTIME (and its coarse variant), gettimeofday and time.
// Monotonic and CPU clocks are left alone, so timers and timeouts measured on them still work.
// When DOPPEL_CLOCK is missing or unreadable, every call passes through unchanged.
//
// With clock_step, DOPPEL_CLOCK_FILE names an 8-byte file holding the clock as Unix nanoseconds,
// which doppel moves forward, with one atomic store, before it passes each request to the app. It
// is mapped once, in the constructor, and a forked child (a Postgres backend) inherits the
// mapping, so each clock call is one load. The clock is then the file's, never earlier than
// DOPPEL_CLOCK.
//
// On macOS it also seeds randomness with DOPPEL_SEED: arc4random and its variants, and getentropy,
// which is where native code there (Go's crypto/rand and runtime among it) gets random bytes. The
// stream is repeatable, not secure. A forked child draws from the stream of the key
// "<parent's key>/fork.<n>", where n counts the parent's forks, as if it had been started with that
// DOPPEL_SEED. Linux has the kernel shim for randomness instead (kernel_linux.go), which also
// reaches programs that don't use libc.
//
// With DOPPEL_SEED set, on both systems, reads of /dev/urandom and /dev/random are seeded too, when
// the process opens the device itself (open, openat, fopen, freopen), duplicates it (dup, dup2,
// dup3), or inherits an open descriptor (fds 0..63), and reads it with read, pread, readv, or stdio
// fread/fgetc/getc/getchar/fgets (on Linux, their large-file, unlocked, and fortified variants too):
// on macOS from the seeded stream, on Linux from getrandom, which the kernel shim answers from its
// stream.

// With fortification, glibc's headers define open, read, and fread inline, and this file defines them.
#undef _FORTIFY_SOURCE
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/time.h>
#include <sys/uio.h>
#include <time.h>
#include <unistd.h>
#ifdef __APPLE__
#include <pthread.h>
#include <sys/random.h>
#else
#include <sys/syscall.h>
#endif

static int active;
static int64_t fixed_sec;
static long fixed_nsec;
// The clock file, mapped, or NULL for a clock that doesn't step.
static const int64_t *clock_file;

// now is the time every wall-clock call answers with.
static void now(int64_t *sec, long *nsec) {
  if (clock_file) {
    int64_t ns = __atomic_load_n(clock_file, __ATOMIC_ACQUIRE);
    int64_t s = ns / 1000000000, n = ns % 1000000000;
    if (n < 0) {
      s--;
      n += 1000000000;
    }
    if (s > fixed_sec || (s == fixed_sec && n > fixed_nsec)) {
      *sec = s;
      *nsec = (long)n;
      return;
    }
  }
  *sec = fixed_sec;
  *nsec = fixed_nsec;
}

// map_clock maps the clock file; without it the clock stays at DOPPEL_CLOCK.
static void map_clock(const char *path) {
  int fd = open(path, O_RDONLY | O_CLOEXEC);
  if (fd < 0) return;
  struct stat st;
  if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_size < (off_t)sizeof(int64_t)) {
    close(fd);
    return;
  }
  void *m = mmap(NULL, sizeof(int64_t), PROT_READ, MAP_SHARED, fd, 0);
  close(fd);
  if (m == MAP_FAILED) return;
  clock_file = m;
  // Let the Node preload use its original Date.now for this mapping. The process
  // and file identities distinguish a new child or a replaced clock file.
  const char *options = getenv("NODE_OPTIONS");
  if (!options || !strstr(options, "/node.cjs\"")) return;
  if (!dlsym(RTLD_DEFAULT, "napi_get_version")) {
    dlerror(); // Other runtimes inherit NODE_OPTIONS too.
    return;
  }
  char id[80];
  snprintf(id, sizeof(id), "%ld:%llu:%llu", (long)getpid(),
           (unsigned long long)st.st_dev, (unsigned long long)st.st_ino);
  setenv("DOPPEL_INTERNAL_MAPPED_CLOCK", id, 1);
}

// days_from_civil counts days from 1970-01-01 to a proleptic Gregorian date.
static int64_t days_from_civil(int64_t y, int64_t m, int64_t d) {
  y -= m <= 2;
  int64_t era = (y >= 0 ? y : y - 399) / 400;
  int64_t yoe = y - era * 400;
  int64_t doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
  int64_t doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
  return era * 146097 + doe - 719468;
}

static int digits(const char **s, int n, int64_t *out) {
  int64_t v = 0;
  for (int i = 0; i < n; i++) {
    char c = (*s)[i];
    if (c < '0' || c > '9') return 0;
    v = v * 10 + (c - '0');
  }
  *s += n;
  *out = v;
  return 1;
}

static int expect(const char **s, const char *chars) {
  for (const char *c = chars; *c; c++) {
    if (**s == *c) {
      (*s)++;
      return 1;
    }
  }
  return 0;
}

// parse reads RFC 3339, such as 2026-01-05T09:00:00Z or 2026-01-05T10:00:00.5+01:00.
static int parse(const char *s) {
  int64_t y, mo, d, h, mi, sec, oh = 0, om = 0;
  if (!digits(&s, 4, &y) || !expect(&s, "-") || !digits(&s, 2, &mo) || !expect(&s, "-") ||
      !digits(&s, 2, &d) || !expect(&s, "Tt ") || !digits(&s, 2, &h) || !expect(&s, ":") ||
      !digits(&s, 2, &mi) || !expect(&s, ":") || !digits(&s, 2, &sec))
    return 0;
  long nsec = 0;
  if (expect(&s, ".")) {
    long scale = 100000000;
    if (*s < '0' || *s > '9') return 0;
    for (; *s >= '0' && *s <= '9'; s++) {
      nsec += (*s - '0') * scale;
      scale /= 10;
    }
  }
  int sign = 0;
  if (expect(&s, "Zz")) {
  } else if (expect(&s, "+")) {
    sign = -1;
  } else if (expect(&s, "-")) {
    sign = 1;
  } else {
    return 0;
  }
  if (sign && (!digits(&s, 2, &oh) || !expect(&s, ":") || !digits(&s, 2, &om))) return 0;
  if (*s || mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || sec > 60) return 0;
  fixed_sec = days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + sec + sign * (oh * 3600 + om * 60);
  fixed_nsec = nsec;
  return 1;
}

// seeded is set when DOPPEL_SEED is.
static int seeded;

#ifdef __APPLE__

// The seeded stream: xoshiro256** keyed by splitmix64.
static uint64_t rng[4];
static uint64_t forks;
// key_hash is the FNV-1a hash of this process's key, so a forked child can extend it.
static uint64_t key_hash;
static pthread_mutex_t rng_lock = PTHREAD_MUTEX_INITIALIZER;

static uint64_t splitmix(uint64_t *x) {
  uint64_t z = (*x += 0x9e3779b97f4a7c15u);
  z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9u;
  z = (z ^ (z >> 27)) * 0x94d049bb133111ebu;
  return z ^ (z >> 31);
}

// fnv continues an FNV-1a hash over s.
static uint64_t fnv(uint64_t h, const char *s) {
  for (; *s; s++) h = (h ^ (unsigned char)*s) * 0x100000001b3u;
  return h;
}

static void rekey(uint64_t key) {
  for (int i = 0; i < 4; i++) rng[i] = splitmix(&key);
}

static uint64_t rotl(uint64_t x, int k) { return (x << k) | (x >> (64 - k)); }

// next must be called with rng_lock held.
static uint64_t next(void) {
  uint64_t out = rotl(rng[1] * 5, 7) * 9, t = rng[1] << 17;
  rng[2] ^= rng[0];
  rng[3] ^= rng[1];
  rng[1] ^= rng[2];
  rng[0] ^= rng[3];
  rng[2] ^= t;
  rng[3] = rotl(rng[3], 45);
  return out;
}

static void fill(void *buf, size_t n) {
  unsigned char *p = buf;
  pthread_mutex_lock(&rng_lock);
  while (n > 0) {
    uint64_t v = next();
    size_t k = n < 8 ? n : 8;
    memcpy(p, &v, k);
    p += k;
    n -= k;
  }
  pthread_mutex_unlock(&rng_lock);
}

static void fork_prepare(void) { pthread_mutex_lock(&rng_lock); }
static void fork_parent(void) {
  forks++;
  pthread_mutex_unlock(&rng_lock);
}
// fork_child runs in the new process, which has one thread: it only computes, without allocating.
static void fork_child(void) {
  forks++;
  char digits[24];
  int i = sizeof digits - 1;
  digits[i] = 0;
  uint64_t n = forks;
  do {
    digits[--i] = (char)('0' + n % 10);
    n /= 10;
  } while (n);
  key_hash = fnv(fnv(key_hash, "/fork."), digits + i);
  rekey(key_hash);
  forks = 0;
  pthread_mutex_unlock(&rng_lock);
}

static void seed(const char *s) {
  // FNV-1a, then splitmix spreads it over the state.
  key_hash = fnv(0xcbf29ce484222325u, s);
  rekey(key_hash);
  pthread_atfork(fork_prepare, fork_parent, fork_child);
  seeded = 1;
}

// random_read fills buf with n seeded bytes and returns n.
static ssize_t random_read(void *buf, size_t n) {
  fill(buf, n);
  return (ssize_t)n;
}

#else

// random_read fills buf from getrandom, which the kernel shim answers from the command's stream
// (without it these are the kernel's random bytes, as the device would give). It returns how many
// bytes it wrote, or -1 when read should go to the device instead.
static ssize_t random_read(void *buf, size_t n) {
#ifdef SYS_getrandom
  int saved = errno;
  for (;;) {
    long r = syscall(SYS_getrandom, buf, n, 0);
    if (r >= 0) {
      errno = saved;
      return r;
    }
    if (errno != EINTR) break;
  }
  errno = saved;
#endif
  return -1;
}

#endif

// Descriptors this process opened or inherited on /dev/urandom or /dev/random, whose reads
// random_read answers: each mark is 1 + the device's index in devices. A mark can outlive its
// descriptor, closed in a way this library doesn't see, and the number be reused, so a read checks
// the descriptor is still that device.
#define MARKS 65536
static unsigned char marks[MARKS];
static unsigned short pushed[MARKS];
static unsigned char any_marked;
// The devices' numbers (st_rdev), each recorded before the first mark that names it.
static dev_t devices[2];
static unsigned char devices_known[2];

static int load_device(int kind) {
  if (__atomic_load_n(&devices_known[kind], __ATOMIC_ACQUIRE)) return 1;
  const char *dev = kind == 0 ? "/dev/urandom" : "/dev/random";
  int saved = errno;
  struct stat dst;
  int ok = stat(dev, &dst) == 0 && S_ISCHR(dst.st_mode);
  errno = saved;
  if (ok) {
    __atomic_store_n(&devices[kind], dst.st_rdev, __ATOMIC_RELAXED);
    __atomic_store_n(&devices_known[kind], 1, __ATOMIC_RELEASE);
  }
  return ok;
}

static void mark_fd(int fd, int kind, dev_t rdev) {
  if (fd < 0 || fd >= MARKS) return;
  pushed[fd] = 0;
  __atomic_store_n(&devices[kind], rdev, __ATOMIC_RELAXED);
  __atomic_store_n(&devices_known[kind], 1, __ATOMIC_RELEASE);
  __atomic_store_n(&marks[fd], (unsigned char)(kind + 1), __ATOMIC_RELEASE);
  __atomic_store_n(&any_marked, 1, __ATOMIC_RELEASE);
}

static void unmark_fd(int fd) {
  if (fd < 0 || fd >= MARKS) return;
  pushed[fd] = 0;
  __atomic_store_n(&marks[fd], 0, __ATOMIC_RELEASE);
}

static void init_inherited_random_fds(void) {
  int have0 = load_device(0);
  int have1 = load_device(1);
  if (!have0 && !have1) return;
  dev_t dev0 = have0 ? __atomic_load_n(&devices[0], __ATOMIC_RELAXED) : 0;
  dev_t dev1 = have1 ? __atomic_load_n(&devices[1], __ATOMIC_RELAXED) : 0;
  int saved = errno;
  for (int fd = 0; fd < 64; fd++) {
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISCHR(st.st_mode)) continue;
    int fl = fcntl(fd, F_GETFL);
    if (fl < 0 || (fl & O_ACCMODE) == O_WRONLY) continue;
    if (have0 && st.st_rdev == dev0) {
      mark_fd(fd, 0, st.st_rdev);
    } else if (have1 && st.st_rdev == dev1) {
      mark_fd(fd, 1, st.st_rdev);
    }
  }
  errno = saved;
}

static int random_name_kind(const char *path) {
  if (!path || !*path) return -1;
  const char *slash = strrchr(path, '/');
  const char *base = slash ? slash + 1 : path;
  if (strcmp(base, "urandom") == 0) return 0;
  if (strcmp(base, "random") == 0) return 1;
  return -1;
}

// watch takes what an open of path with flags returned, and marks it when it is a descriptor on
// /dev/urandom or /dev/random opened for reading. It returns fd.
static int watch(int fd, const char *path, int flags) {
  if (!seeded || fd < 0 || fd >= MARKS) return fd;
  if ((flags & O_ACCMODE) == O_WRONLY || !path) {
    if (__atomic_load_n(&marks[fd], __ATOMIC_RELAXED)) unmark_fd(fd);
    return fd;
  }
  int kind = random_name_kind(path);
  if (kind < 0) {
    if (__atomic_load_n(&marks[fd], __ATOMIC_RELAXED)) unmark_fd(fd);
    return fd;
  }
  int saved = errno;
  struct stat st;
  int is_exact = strcmp(path, "/dev/urandom") == 0 || strcmp(path, "/dev/random") == 0;
  if (fstat(fd, &st) == 0 && S_ISCHR(st.st_mode) &&
      (is_exact || (load_device(kind) && st.st_rdev == __atomic_load_n(&devices[kind], __ATOMIC_RELAXED)))) {
    mark_fd(fd, kind, st.st_rdev);
  } else if (__atomic_load_n(&marks[fd], __ATOMIC_RELAXED)) {
    unmark_fd(fd);
  }
  errno = saved;
  return fd;
}

static int watch_at(int fd, int dirfd, const char *path, int flags) {
  (void)dirfd;
  return watch(fd, path, flags);
}

static FILE *watch_file(FILE *fp, const char *path, const char *mode) {
  if (!fp || !seeded) return fp;
  int saved = errno;
  int fd = fileno(fp);
  errno = saved;
  int flags = (mode && (strchr(mode, 'r') || strchr(mode, '+'))) ? O_RDONLY : O_WRONLY;
  if (!path) {
    if (flags == O_WRONLY && fd >= 0 && fd < MARKS && __atomic_load_n(&marks[fd], __ATOMIC_RELAXED)) unmark_fd(fd);
    return fp;
  }
  watch(fd, path, flags);
  return fp;
}

static int random_fd(int fd);

static int watch_dup(int newfd, int oldfd) {
  if (!seeded || newfd < 0 || newfd >= MARKS || newfd == oldfd) return newfd;
  if (random_fd(oldfd)) {
    int mark = __atomic_load_n(&marks[oldfd], __ATOMIC_ACQUIRE);
    if (mark > 0) {
      pushed[newfd] = 0;
      __atomic_store_n(&marks[newfd], (unsigned char)mark, __ATOMIC_RELEASE);
      __atomic_store_n(&any_marked, 1, __ATOMIC_RELEASE);
      return newfd;
    }
  }
  if (__atomic_load_n(&marks[newfd], __ATOMIC_RELAXED)) unmark_fd(newfd);
  return newfd;
}

static int random_fill(void *buf, size_t n) {
  unsigned char *p = (unsigned char *)buf;
  size_t left = n;
  while (left > 0) {
    ssize_t r = random_read(p, left);
    if (r <= 0) return 0;
    p += (size_t)r;
    left -= (size_t)r;
  }
  return 1;
}

// random_fd reports whether fd is a marked descriptor that is still its random device, and drops
// the mark when it isn't.
static int random_fd(int fd) {
  if (fd < 0 || fd >= MARKS || !__atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) return 0;
  int mark = __atomic_load_n(&marks[fd], __ATOMIC_ACQUIRE);
  if (!mark) return 0;
  int saved = errno;
  struct stat st;
  int same = fstat(fd, &st) == 0 && S_ISCHR(st.st_mode) &&
             st.st_rdev == __atomic_load_n(&devices[mark - 1], __ATOMIC_RELAXED);
  errno = saved;
  if (!same) {
    pushed[fd] = 0;
    __atomic_store_n(&marks[fd], 0, __ATOMIC_RELAXED);
  }
  return same;
}

static ssize_t seeded_readv(int fd, const struct iovec *iov, int iovcnt) {
  if (iovcnt <= 0 || !iov || !random_fd(fd)) return -1;
  ssize_t total = 0;
  for (int i = 0; i < iovcnt; i++) {
    if (iov[i].iov_len == 0) continue;
    size_t want = iov[i].iov_len;
    if (want > (size_t)(SSIZE_MAX - total)) want = (size_t)(SSIZE_MAX - total);
    if (want == 0) break;
    ssize_t r = random_read(iov[i].iov_base, want);
    if (r < 0) return total > 0 ? total : -1;
    total += r;
    if ((size_t)r < want) break;
  }
  return total;
}

static int random_stream_fd(FILE *stream) {
  if (!stream || !seeded || !__atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) return -1;
  int saved = errno;
  int fd = fileno(stream);
  errno = saved;
  return random_fd(fd) ? fd : -1;
}

static int seeded_fread_unlocked(void *ptr, size_t total, FILE *stream) {
  int fd = random_stream_fd(stream);
  if (fd < 0) return -1;
  unsigned char *out = (unsigned char *)ptr;
  if (total > 0 && pushed[fd]) {
    unsigned char ch = (unsigned char)(pushed[fd] - 1);
    if (total > 1 && !random_fill(out + 1, total - 1)) return 0;
    out[0] = ch;
    pushed[fd] = 0;
    return 1;
  }
  return random_fill(out, total);
}

static int seeded_fgetc_unlocked(FILE *stream, unsigned char *ch) {
  int fd = random_stream_fd(stream);
  if (fd < 0) return -1;
  if (pushed[fd]) {
    *ch = (unsigned char)(pushed[fd] - 1);
    pushed[fd] = 0;
    return 1;
  }
  return random_fill(ch, 1);
}

static int seeded_fgets_unlocked(char *s, int size, FILE *stream) {
  if (!s || size <= 0) return -1;
  int fd = random_stream_fd(stream);
  if (fd < 0) return -1;
  int i = 0;
  while (i < size - 1) {
    unsigned char ch = 0;
    if (pushed[fd]) {
      ch = (unsigned char)(pushed[fd] - 1);
      pushed[fd] = 0;
    } else if (!random_fill(&ch, 1)) {
      if (i == 0) return 0;
      break;
    }
    s[i++] = (char)ch;
    if (ch == '\n') break;
  }
  s[i] = '\0';
  return 1;
}

static int seeded_ungetc_unlocked(int c, FILE *stream) {
  int fd = random_stream_fd(stream);
  if (fd < 0) return -2;
  if (c == EOF || pushed[fd]) return EOF;
  pushed[fd] = (unsigned short)((unsigned char)c + 1);
  return (int)(unsigned char)c;
}

// OPEN_MODE reads open's mode argument into mode, in a function whose last named parameter is
// flags. The argument is there only when the flags create a file.
#ifdef O_TMPFILE
#define NEEDS_MODE(flags) (((flags) & O_CREAT) || ((flags) & O_TMPFILE) == O_TMPFILE)
#else
#define NEEDS_MODE(flags) ((flags) & O_CREAT)
#endif
#define OPEN_MODE(flags, mode)  \
  do {                          \
    if (NEEDS_MODE(flags)) {    \
      va_list ap;               \
      va_start(ap, flags);      \
      mode = va_arg(ap, int);   \
      va_end(ap);               \
    }                           \
  } while (0)

__attribute__((constructor)) static void init(void) {
  const char *clock = getenv("DOPPEL_CLOCK");
  active = clock && parse(clock);
  const char *file = getenv("DOPPEL_CLOCK_FILE");
  if (active && file && *file) map_clock(file);
  const char *s = getenv("DOPPEL_SEED");
#ifdef __APPLE__
  if (s) seed(s);
#else
  seeded = s != NULL;
#endif
  if (seeded) init_inherited_random_fds();
}

static int fixed(clockid_t id) {
#ifdef CLOCK_REALTIME_COARSE
  if (id == CLOCK_REALTIME_COARSE) return active;
#endif
  return active && id == CLOCK_REALTIME;
}

#ifdef __APPLE__

// macOS: dyld's interpose section swaps the functions in every image, including libraries loaded
// later. Calls from inside this library still reach the originals.
#define INTERPOSE(replacement, original)                                                  \
  __attribute__((used)) static struct {                                                    \
    const void *r;                                                                          \
    const void *o;                                                                          \
  } interpose_##original __attribute__((section("__DATA,__interpose"))) = {(const void *)replacement, \
                                                                            (const void *)original}

static int doppel_clock_gettime(clockid_t id, struct timespec *ts) {
  if (!fixed(id)) return clock_gettime(id, ts);
  int64_t sec;
  long nsec;
  now(&sec, &nsec);
  ts->tv_sec = sec;
  ts->tv_nsec = nsec;
  return 0;
}

static uint64_t doppel_clock_gettime_nsec_np(clockid_t id) {
  if (!fixed(id)) return clock_gettime_nsec_np(id);
  int64_t sec;
  long nsec;
  now(&sec, &nsec);
  return (uint64_t)sec * 1000000000u + (uint64_t)nsec;
}

static int doppel_gettimeofday(struct timeval *tv, void *tz) {
  if (!active) return gettimeofday(tv, tz);
  if (tv) {
    int64_t sec;
    long nsec;
    now(&sec, &nsec);
    tv->tv_sec = sec;
    tv->tv_usec = nsec / 1000;
  }
  return 0;
}

static time_t doppel_time(time_t *t) {
  if (!active) return time(t);
  int64_t sec;
  long nsec;
  now(&sec, &nsec);
  if (t) *t = sec;
  return sec;
}

#ifdef TIME_UTC
static int doppel_timespec_get(struct timespec *ts, int base) {
  if (!active || base != TIME_UTC || !ts) return timespec_get(ts, base);
  int64_t sec;
  long nsec;
  now(&sec, &nsec);
  ts->tv_sec = sec;
  ts->tv_nsec = nsec;
  return TIME_UTC;
}
#endif

static void doppel_arc4random_buf(void *buf, size_t n) {
  if (!seeded) {
    arc4random_buf(buf, n);
    return;
  }
  fill(buf, n);
}

static uint32_t doppel_arc4random(void) {
  if (!seeded) return arc4random();
  uint32_t v;
  fill(&v, sizeof v);
  return v;
}

static uint32_t doppel_arc4random_uniform(uint32_t upper) {
  if (!seeded) return arc4random_uniform(upper);
  if (upper < 2) return 0;
  // Reject values below 2^32 mod upper, so every result is equally likely.
  uint32_t floor = -upper % upper, v;
  do fill(&v, sizeof v);
  while (v < floor);
  return v % upper;
}

static int doppel_getentropy(void *buf, size_t n) {
  if (!seeded) return getentropy(buf, n);
  if (n > 256) {
    errno = EIO;
    return -1;
  }
  fill(buf, n);
  return 0;
}

static int doppel_open(const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch(open(path, flags, mode), path, flags);
}

static int doppel_openat(int dirfd, const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch_at(openat(dirfd, path, flags, mode), dirfd, path, flags);
}

static FILE *doppel_fopen(const char *path, const char *mode) {
  return watch_file(fopen(path, mode), path, mode);
}

static FILE *doppel_freopen(const char *path, const char *mode, FILE *stream) {
  return watch_file(freopen(path, mode, stream), path, mode);
}

static int doppel_dup(int oldfd) {
  return watch_dup(dup(oldfd), oldfd);
}

static int doppel_dup2(int oldfd, int newfd) {
  return watch_dup(dup2(oldfd, newfd), oldfd);
}

static ssize_t doppel_read(int fd, void *buf, size_t n) {
  if (n > 0 && random_fd(fd)) return random_read(buf, n);
  return read(fd, buf, n);
}

static ssize_t doppel_pread(int fd, void *buf, size_t n, off_t off) {
  if (n > 0 && off >= 0 && random_fd(fd)) return random_read(buf, n);
  return pread(fd, buf, n, off);
}

static ssize_t doppel_readv(int fd, const struct iovec *iov, int iovcnt) {
  ssize_t r = seeded_readv(fd, iov, iovcnt);
  if (r >= 0) return r;
  return readv(fd, iov, iovcnt);
}

static size_t doppel_fread(void *ptr, size_t size, size_t nmemb, FILE *stream) {
  if (size > 0 && nmemb > 0 && size <= SIZE_MAX / nmemb && stream && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fread_unlocked(ptr, size * nmemb, stream);
    funlockfile(stream);
    if (r == 1) return nmemb;
  }
  return fread(ptr, size, nmemb, stream);
}

#undef getc
#undef getc_unlocked
#undef getchar
#undef getchar_unlocked

static int doppel_fgetc(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stream);
    int r = seeded_fgetc_unlocked(stream, &c);
    funlockfile(stream);
    if (r == 1) return (int)c;
  }
  return fgetc(stream);
}

static int doppel_getc(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stream);
    int r = seeded_fgetc_unlocked(stream, &c);
    funlockfile(stream);
    if (r == 1) return (int)c;
  }
  return getc(stream);
}

static int doppel_getc_unlocked(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stream, &c) == 1) return (int)c;
  }
  return getc_unlocked(stream);
}

static int doppel_getchar(void) {
  if (stdin && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stdin);
    int r = seeded_fgetc_unlocked(stdin, &c);
    funlockfile(stdin);
    if (r == 1) return (int)c;
  }
  return getchar();
}

static int doppel_getchar_unlocked(void) {
  if (stdin && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stdin, &c) == 1) return (int)c;
  }
  return getchar_unlocked();
}

static char *doppel_fgets(char *s, int size, FILE *stream) {
  if (stream && s && size > 0 && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fgets_unlocked(s, size, stream);
    funlockfile(stream);
    if (r == 1) return s;
  }
  return fgets(s, size, stream);
}

static int doppel_ungetc(int c, FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_ungetc_unlocked(c, stream);
    funlockfile(stream);
    if (r != -2) return r;
  }
  return ungetc(c, stream);
}

INTERPOSE(doppel_arc4random_buf, arc4random_buf);
INTERPOSE(doppel_arc4random, arc4random);
INTERPOSE(doppel_arc4random_uniform, arc4random_uniform);
INTERPOSE(doppel_getentropy, getentropy);
INTERPOSE(doppel_clock_gettime, clock_gettime);
INTERPOSE(doppel_clock_gettime_nsec_np, clock_gettime_nsec_np);
INTERPOSE(doppel_gettimeofday, gettimeofday);
INTERPOSE(doppel_time, time);
#ifdef TIME_UTC
INTERPOSE(doppel_timespec_get, timespec_get);
#endif
INTERPOSE(doppel_open, open);
INTERPOSE(doppel_openat, openat);
INTERPOSE(doppel_fopen, fopen);
INTERPOSE(doppel_freopen, freopen);
INTERPOSE(doppel_dup, dup);
INTERPOSE(doppel_dup2, dup2);
INTERPOSE(doppel_read, read);
INTERPOSE(doppel_pread, pread);
INTERPOSE(doppel_readv, readv);
INTERPOSE(doppel_fread, fread);
INTERPOSE(doppel_fgetc, fgetc);
INTERPOSE(doppel_getc, getc);
INTERPOSE(doppel_getc_unlocked, getc_unlocked);
INTERPOSE(doppel_getchar, getchar);
INTERPOSE(doppel_getchar_unlocked, getchar_unlocked);
INTERPOSE(doppel_fgets, fgets);
INTERPOSE(doppel_ungetc, ungetc);

#else

// Linux: these definitions come before libc's in symbol lookup; other clocks go to the next
// definition, libc's.

// Deep binding would let a plugin bypass preloaded clock functions (Prisma uses it).
// Keep normal loader symbol ordering while the fixed clock is active.
void *dlopen(const char *path, int flags) {
  void *(*next)(const char *, int) = dlsym(RTLD_NEXT, "dlopen");
#ifdef RTLD_DEEPBIND
  if (active) flags &= ~RTLD_DEEPBIND;
#endif
  return next(path, flags);
}

int clock_gettime(clockid_t id, struct timespec *ts) {
  if (fixed(id)) {
    int64_t sec;
    long nsec;
    now(&sec, &nsec);
    ts->tv_sec = sec;
    ts->tv_nsec = nsec;
    return 0;
  }
  int (*next)(clockid_t, struct timespec *) = (int (*)(clockid_t, struct timespec *))dlsym(RTLD_NEXT, "clock_gettime");
  return next(id, ts);
}

// gettimeofday's declared argument types vary between libc versions, so it is defined under another
// name and exported as gettimeofday.
int doppel_gettimeofday(struct timeval *tv, void *tz) __asm__("gettimeofday");
int doppel_gettimeofday(struct timeval *tv, void *tz) {
  if (active) {
    if (tv) {
      int64_t sec;
      long nsec;
      now(&sec, &nsec);
      tv->tv_sec = sec;
      tv->tv_usec = nsec / 1000;
    }
    return 0;
  }
  int (*next)(struct timeval *, void *) = (int (*)(struct timeval *, void *))dlsym(RTLD_NEXT, "gettimeofday");
  return next(tv, tz);
}

time_t time(time_t *t) {
  if (active) {
    int64_t sec;
    long nsec;
    now(&sec, &nsec);
    if (t) *t = sec;
    return sec;
  }
  time_t (*next)(time_t *) = (time_t(*)(time_t *))dlsym(RTLD_NEXT, "time");
  return next(t);
}

#ifdef TIME_UTC
int timespec_get(struct timespec *ts, int base) {
  if (active && base == TIME_UTC && ts) {
    int64_t sec;
    long nsec;
    now(&sec, &nsec);
    ts->tv_sec = sec;
    ts->tv_nsec = nsec;
    return TIME_UTC;
  }
  int (*next)(struct timespec *, int) = (int (*)(struct timespec *, int))dlsym(RTLD_NEXT, "timespec_get");
  return next(ts, base);
}
#endif

// read runs often, so the next definitions of these are looked up once.
static void *next_open, *next_open64, *next_open_2, *next_open64_2;
static void *next_openat, *next_openat64, *next_openat_2, *next_openat64_2;
static void *next_fopen, *next_fopen64, *next_freopen, *next_freopen64;
static void *next_dup, *next_dup2, *next_dup3;
static void *next_read, *next_read_chk, *next_pread, *next_pread_chk, *next_readv;
#ifdef __GLIBC__
static void *next_pread64, *next_pread64_chk;
#endif
static void *next_fread, *next_fread_chk, *next_fread_unlocked, *next_fread_unlocked_chk;
static void *next_fgetc, *next_fgetc_unlocked, *next_getc, *next_io_getc, *next_getc_unlocked, *next_uflow;
static void *next_getchar, *next_getchar_unlocked, *next_fgets, *next_fgets_chk, *next_ungetc;

static void *lookup(void **slot, const char *name) {
  void *f = __atomic_load_n(slot, __ATOMIC_RELAXED);
  if (!f) {
    f = dlsym(RTLD_NEXT, name);
    __atomic_store_n(slot, f, __ATOMIC_RELAXED);
  }
  return f;
}

typedef int (*open_fn)(const char *, int, ...);
typedef int (*open_2_fn)(const char *, int);
typedef int (*openat_fn)(int, const char *, int, ...);
typedef int (*openat_2_fn)(int, const char *, int);
typedef FILE *(*fopen_fn)(const char *, const char *);
typedef FILE *(*freopen_fn)(const char *, const char *, FILE *);

int open(const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch(((open_fn)lookup(&next_open, "open"))(path, flags, mode), path, flags);
}

// Programs built with large-file support, Node among them, call open64.
int open64(const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch(((open_fn)lookup(&next_open64, "open64"))(path, flags, mode), path, flags);
}

// Programs built with _FORTIFY_SOURCE call these for an open whose flags aren't known when compiled.
int __open_2(const char *path, int flags) {
  return watch(((open_2_fn)lookup(&next_open_2, "__open_2"))(path, flags), path, flags);
}

int __open64_2(const char *path, int flags) {
  return watch(((open_2_fn)lookup(&next_open64_2, "__open64_2"))(path, flags), path, flags);
}

int openat(int dirfd, const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch_at(((openat_fn)lookup(&next_openat, "openat"))(dirfd, path, flags, mode), dirfd, path, flags);
}

int openat64(int dirfd, const char *path, int flags, ...) {
  int mode = 0;
  OPEN_MODE(flags, mode);
  return watch_at(((openat_fn)lookup(&next_openat64, "openat64"))(dirfd, path, flags, mode), dirfd, path, flags);
}

int __openat_2(int dirfd, const char *path, int flags) {
  return watch_at(((openat_2_fn)lookup(&next_openat_2, "__openat_2"))(dirfd, path, flags), dirfd, path, flags);
}

int __openat64_2(int dirfd, const char *path, int flags) {
  return watch_at(((openat_2_fn)lookup(&next_openat64_2, "__openat64_2"))(dirfd, path, flags), dirfd, path, flags);
}

FILE *fopen(const char *path, const char *mode) {
  return watch_file(((fopen_fn)lookup(&next_fopen, "fopen"))(path, mode), path, mode);
}

FILE *fopen64(const char *path, const char *mode) {
  return watch_file(((fopen_fn)lookup(&next_fopen64, "fopen64"))(path, mode), path, mode);
}

FILE *freopen(const char *path, const char *mode, FILE *stream) {
  return watch_file(((freopen_fn)lookup(&next_freopen, "freopen"))(path, mode, stream), path, mode);
}

FILE *freopen64(const char *path, const char *mode, FILE *stream) {
  return watch_file(((freopen_fn)lookup(&next_freopen64, "freopen64"))(path, mode, stream), path, mode);
}

int dup(int oldfd) {
  return watch_dup(((int (*)(int))lookup(&next_dup, "dup"))(oldfd), oldfd);
}

int dup2(int oldfd, int newfd) {
  return watch_dup(((int (*)(int, int))lookup(&next_dup2, "dup2"))(oldfd, newfd), oldfd);
}

int dup3(int oldfd, int newfd, int flags) {
  return watch_dup(((int (*)(int, int, int))lookup(&next_dup3, "dup3"))(oldfd, newfd, flags), oldfd);
}

// seeded_read answers a read of n bytes from fd with random_read, or returns -1 when the read
// should go on to libc.
static ssize_t seeded_read(int fd, void *buf, size_t n) {
  return n > 0 && random_fd(fd) ? random_read(buf, n) : -1;
}

ssize_t read(int fd, void *buf, size_t n) {
  ssize_t r = seeded_read(fd, buf, n);
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t))lookup(&next_read, "read"))(fd, buf, n);
}

// Programs built with _FORTIFY_SOURCE call this for a read into a buffer of known size. A read
// longer than the buffer goes to libc, which stops the program.
ssize_t __read_chk(int fd, void *buf, size_t n, size_t size) {
  ssize_t r = n <= size ? seeded_read(fd, buf, n) : -1;
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t, size_t))lookup(&next_read_chk, "__read_chk"))(fd, buf, n, size);
}

ssize_t pread(int fd, void *buf, size_t n, off_t off) {
  ssize_t r = off >= 0 ? seeded_read(fd, buf, n) : -1;
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t, off_t))lookup(&next_pread, "pread"))(fd, buf, n, off);
}

ssize_t __pread_chk(int fd, void *buf, size_t n, off_t off, size_t size) {
  ssize_t r = (off >= 0 && n <= size) ? seeded_read(fd, buf, n) : -1;
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t, off_t, size_t))lookup(&next_pread_chk, "__pread_chk"))(fd, buf, n, off, size);
}

#ifdef __GLIBC__
ssize_t pread64(int fd, void *buf, size_t n, off64_t off) {
  ssize_t r = off >= 0 ? seeded_read(fd, buf, n) : -1;
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t, off64_t))lookup(&next_pread64, "pread64"))(fd, buf, n, off);
}

ssize_t __pread64_chk(int fd, void *buf, size_t n, off64_t off, size_t size) {
  ssize_t r = (off >= 0 && n <= size) ? seeded_read(fd, buf, n) : -1;
  if (r >= 0) return r;
  return ((ssize_t(*)(int, void *, size_t, off64_t, size_t))lookup(&next_pread64_chk, "__pread64_chk"))(fd, buf, n, off, size);
}
#endif

ssize_t readv(int fd, const struct iovec *iov, int iovcnt) {
  ssize_t r = seeded_readv(fd, iov, iovcnt);
  if (r >= 0) return r;
  return ((ssize_t(*)(int, const struct iovec *, int))lookup(&next_readv, "readv"))(fd, iov, iovcnt);
}

size_t fread(void *ptr, size_t size, size_t nmemb, FILE *stream) {
  if (size > 0 && nmemb > 0 && size <= SIZE_MAX / nmemb && stream && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fread_unlocked(ptr, size * nmemb, stream);
    funlockfile(stream);
    if (r == 1) return nmemb;
  }
  return ((size_t(*)(void *, size_t, size_t, FILE *))lookup(&next_fread, "fread"))(ptr, size, nmemb, stream);
}

size_t __fread_chk(void *ptr, size_t ptrlen, size_t size, size_t nmemb, FILE *stream) {
  if (size > 0 && nmemb > 0 && size <= SIZE_MAX / nmemb && size * nmemb <= ptrlen && stream && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fread_unlocked(ptr, size * nmemb, stream);
    funlockfile(stream);
    if (r == 1) return nmemb;
  }
  return ((size_t(*)(void *, size_t, size_t, size_t, FILE *))lookup(&next_fread_chk, "__fread_chk"))(ptr, ptrlen, size, nmemb, stream);
}

// Export under real libc names via __asm__ so glibc's -O2 extern inline wrappers in <bits/stdio.h>
// don't collide with these definitions.
size_t doppel_fread_unlocked(void *ptr, size_t size, size_t nmemb, FILE *stream) __asm__("fread_unlocked");
size_t doppel_fread_unlocked(void *ptr, size_t size, size_t nmemb, FILE *stream) {
  if (size > 0 && nmemb > 0 && size <= SIZE_MAX / nmemb && stream && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    if (seeded_fread_unlocked(ptr, size * nmemb, stream) == 1) return nmemb;
  }
  return ((size_t(*)(void *, size_t, size_t, FILE *))lookup(&next_fread_unlocked, "fread_unlocked"))(ptr, size, nmemb, stream);
}

size_t __fread_unlocked_chk(void *ptr, size_t ptrlen, size_t size, size_t nmemb, FILE *stream) {
  if (size > 0 && nmemb > 0 && size <= SIZE_MAX / nmemb && size * nmemb <= ptrlen && stream && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    if (seeded_fread_unlocked(ptr, size * nmemb, stream) == 1) return nmemb;
  }
  return ((size_t(*)(void *, size_t, size_t, size_t, FILE *))lookup(&next_fread_unlocked_chk, "__fread_unlocked_chk"))(
      ptr, ptrlen, size, nmemb, stream);
}

int fgetc(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stream);
    int r = seeded_fgetc_unlocked(stream, &c);
    funlockfile(stream);
    if (r == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_fgetc, "fgetc"))(stream);
}

int doppel_fgetc_unlocked(FILE *stream) __asm__("fgetc_unlocked");
int doppel_fgetc_unlocked(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stream, &c) == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_fgetc_unlocked, "fgetc_unlocked"))(stream);
}

int doppel_getc(FILE *stream) __asm__("getc");
int doppel_getc(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stream);
    int r = seeded_fgetc_unlocked(stream, &c);
    funlockfile(stream);
    if (r == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_getc, "getc"))(stream);
}

int doppel_io_getc(FILE *stream) __asm__("_IO_getc");
int doppel_io_getc(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stream);
    int r = seeded_fgetc_unlocked(stream, &c);
    funlockfile(stream);
    if (r == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_io_getc, "_IO_getc"))(stream);
}

int doppel_getc_unlocked(FILE *stream) __asm__("getc_unlocked");
int doppel_getc_unlocked(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stream, &c) == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_getc_unlocked, "getc_unlocked"))(stream);
}

// glibc inlines getc_unlocked, fgetc_unlocked, getchar_unlocked, and small fread_unlocked calls
// directly to __uflow when the FILE buffer is empty.
int doppel_uflow(FILE *stream) __asm__("__uflow");
int doppel_uflow(FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stream, &c) == 1) return (int)c;
  }
  return ((int (*)(FILE *))lookup(&next_uflow, "__uflow"))(stream);
}

int doppel_getchar(void) __asm__("getchar");
int doppel_getchar(void) {
  if (stdin && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    flockfile(stdin);
    int r = seeded_fgetc_unlocked(stdin, &c);
    funlockfile(stdin);
    if (r == 1) return (int)c;
  }
  return ((int (*)(void))lookup(&next_getchar, "getchar"))();
}

int doppel_getchar_unlocked(void) __asm__("getchar_unlocked");
int doppel_getchar_unlocked(void) {
  if (stdin && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    unsigned char c = 0;
    if (seeded_fgetc_unlocked(stdin, &c) == 1) return (int)c;
  }
  return ((int (*)(void))lookup(&next_getchar_unlocked, "getchar_unlocked"))();
}

char *fgets(char *s, int size, FILE *stream) {
  if (stream && s && size > 0 && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fgets_unlocked(s, size, stream);
    funlockfile(stream);
    if (r == 1) return s;
  }
  return ((char *(*)(char *, int, FILE *))lookup(&next_fgets, "fgets"))(s, size, stream);
}

char *__fgets_chk(char *s, size_t buflen, int size, FILE *stream) {
  if (stream && s && size > 0 && (size_t)size <= buflen && seeded &&
      __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_fgets_unlocked(s, size, stream);
    funlockfile(stream);
    if (r == 1) return s;
  }
  return ((char *(*)(char *, size_t, int, FILE *))lookup(&next_fgets_chk, "__fgets_chk"))(s, buflen, size, stream);
}

int ungetc(int c, FILE *stream) {
  if (stream && seeded && __atomic_load_n(&any_marked, __ATOMIC_ACQUIRE)) {
    flockfile(stream);
    int r = seeded_ungetc_unlocked(c, stream);
    funlockfile(stream);
    if (r != -2) return r;
  }
  return ((int (*)(int, FILE *))lookup(&next_ungetc, "ungetc"))(c, stream);
}

#endif
