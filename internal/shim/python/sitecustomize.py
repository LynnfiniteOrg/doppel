"""doppel's Python runtime shim, loaded via PYTHONPATH as sitecustomize.

Every Python process that doppel starts imports this file, so it loads only
what it needs straight away. Patches for other standard library modules are
applied when the program first imports them (see _on_import), or at once for
modules that are already loaded.
"""

import _collections
import _thread
import _weakref
import errno
import os
import stat
import sys
import time as _time_mod

_allocate_lock = _thread.allocate_lock

_SYS_PREFIX_ATTR = "_doppel_shim_installed"


def _chain_other_sitecustomize(here):
    here_norm = os.path.normcase(os.path.realpath(here))
    others = [p for p in sys.path if os.path.normcase(os.path.realpath(p or ".")) != here_norm]
    if not others:
        return
    try:
        # The objects behind importlib.machinery.PathFinder and
        # importlib.util.module_from_spec, without importing those modules.
        from _frozen_importlib import module_from_spec
        from _frozen_importlib_external import PathFinder
    except ImportError:
        from importlib.machinery import PathFinder
        from importlib.util import module_from_spec
    spec = PathFinder.find_spec("sitecustomize", others)
    if spec is None or spec.loader is None:
        return
    mod = module_from_spec(spec)
    try:
        spec.loader.exec_module(mod)
    except ImportError:
        return
    for k, v in mod.__dict__.items():
        if not k.startswith("_"):
            globals().setdefault(k, v)


def _should_activate():
    return any(
        os.environ.get(k) is not None
        for k in ("DOPPEL_CLOCK", "DOPPEL_SEED", "DOPPEL_OUTBOUND_PROXY", "DOPPEL_APP_SOCKET")
    )


def _days_from_civil(y, m, d):
    if m <= 2:
        y -= 1
    era = (y if y >= 0 else y - 399) // 400
    yoe = y - era * 400
    doy = (153 * (m + (-3 if m > 2 else 9)) + 2) // 5 + d - 1
    doe = yoe * 365 + yoe // 4 - yoe // 100 + doy
    return era * 146097 + doe - 719468


_RFC3339_PATTERN = (
    r"^(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:[Zz]|([+-])(\d{2}):(\d{2}))$"
)
_rfc3339_re = None


def _rfc3339_fields(s):
    # The timestamps doppel writes are plain UTC, such as
    # 2026-01-05T09:00:00Z or 2026-01-05T09:00:00.000Z. Read those without
    # the re module, which most short scripts never load. Any other spelling
    # goes through the full pattern.
    n = len(s)
    if (
        n >= 20
        and s.isascii()
        and s[4] == "-"
        and s[7] == "-"
        and s[10] == "T"
        and s[13] == ":"
        and s[16] == ":"
        and s[n - 1] == "Z"
        and (s[0:4] + s[5:7] + s[8:10] + s[11:13] + s[14:16] + s[17:19]).isdigit()
    ):
        if n == 20:
            return s[0:4], s[5:7], s[8:10], s[11:13], s[14:16], s[17:19], None, None, None, None
        frac = s[20 : n - 1]
        if s[19] == "." and frac.isdigit():
            return s[0:4], s[5:7], s[8:10], s[11:13], s[14:16], s[17:19], frac, None, None, None
    global _rfc3339_re
    if _rfc3339_re is None:
        import re

        _rfc3339_re = re.compile(_RFC3339_PATTERN)
    m = _rfc3339_re.match(s)
    return m.groups() if m else None


def _parse_rfc3339_ns(s):
    if not s:
        return None
    g = _rfc3339_fields(s)
    if g is None:
        return None
    y, mo, d, h, mi, sec = (int(v) for v in g[:6])
    if mo < 1 or mo > 12 or d < 1 or d > 31 or h > 23 or mi > 59 or sec > 60:
        return None
    frac = g[6] or ""
    nsec = int((frac + "000000000")[:9])
    offset = 0
    if g[7]:
        sign = -1 if g[7] == "+" else 1
        offset = sign * (int(g[8]) * 3600 + int(g[9]) * 60)
    total_sec = _days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + sec + offset
    return total_sec * 1_000_000_000 + nsec


def _fnv1a_32(data):
    h = 0x811C9DC5
    for b in data:
        h = ((h ^ b) * 16777619) & 0xFFFFFFFF
    return h


def _fixed_pid_for(key):
    h = _fnv1a_32(key.encode("utf-8"))
    n = h % (3 * (1 << 28))
    return 4194304 + 4 * (n // 3) + (n % 3) + 1


_sha256 = None


def _sha256_digest(data):
    global _sha256
    if _sha256 is None:
        # The interpreter's built-in SHA-256 gives the same digest as hashlib
        # without loading OpenSSL into processes that only need a few bytes.
        try:
            from _sha2 import sha256
        except ImportError:
            try:
                from _sha256 import sha256
            except ImportError:
                from hashlib import sha256
        _sha256 = sha256
    return _sha256(data).digest()


class _Stream:
    __slots__ = ("_prefix", "_counter", "_buf", "_pos", "_lock", "_mt")

    def __init__(self, key):
        self._prefix = ("doppel python shim\x00" + key + "\x00").encode("utf-8")
        self._counter = 0
        self._buf = b""
        self._pos = 0
        self._lock = _allocate_lock()
        self._mt = None

    def _read_unlocked(self, n):
        if n <= 0:
            return b""
        out = bytearray()
        while len(out) < n:
            avail = len(self._buf) - self._pos
            if avail == 0:
                digest = _sha256_digest(self._prefix + self._counter.to_bytes(8, "little"))
                self._counter += 1
                self._buf = digest
                self._pos = 0
                avail = 32
            take = min(n - len(out), avail)
            out.extend(self._buf[self._pos : self._pos + take])
            self._pos += take
        return bytes(out)

    def read(self, n):
        if n <= 0:
            return b""
        with self._lock:
            return self._read_unlocked(n)

    def _mt_unlocked(self, cls):
        if self._mt is None:
            self._mt = cls(_sha256_digest(self._prefix + b"random\x00"))
        return self._mt


class _RequestState:
    __slots__ = ("key", "stream", "sites", "counts", "lock")

    def __init__(self, key):
        self.key = key
        self.stream = _Stream(key)
        self.sites = {}
        self.counts = {}
        self.lock = _allocate_lock()


def _install():
    if getattr(sys, _SYS_PREFIX_ATTR, False):
        return
    setattr(sys, _SYS_PREFIX_ATTR, True)

    here = os.path.dirname(os.path.abspath(__file__))
    if not _should_activate():
        _chain_other_sitecustomize(here)
        return

    # ------------------------------------------------ patches applied on import
    # "eager" loads and patches every module at startup, as the shim always
    # did before. It stays the default on Windows.
    _mode = os.environ.get("DOPPEL_INTERNAL_PYTHON_SHIM", "")
    _eager = _mode == "eager" or (os.name == "nt" and _mode != "lazy")
    _pending = {}

    def _initializing(mod):
        return bool(getattr(getattr(mod, "__spec__", None), "_initializing", False))

    class _PatchLoader:
        """Stands in for a module's loader until the module has run."""

        def __init__(self, loader, name):
            self._doppel_loader = loader
            self._doppel_name = name

        def __getattr__(self, attr):
            return getattr(self._doppel_loader, attr)

        def create_module(self, spec):
            create = getattr(self._doppel_loader, "create_module", None)
            return create(spec) if create is not None else None

        def exec_module(self, module):
            loader = self._doppel_loader
            spec = getattr(module, "__spec__", None)
            if spec is not None and getattr(spec, "loader", None) is self:
                spec.loader = loader
            if getattr(module, "__loader__", None) is self:
                module.__loader__ = loader
            name = self._doppel_name
            entry = _pending.get(name)
            if entry is None or sys.modules.get(name) is not module:
                # Not the import of the module itself, for example runpy or a
                # caller running a private copy from the spec.
                return loader.exec_module(module)
            if entry[1] is None:
                loader.exec_module(module)
            else:
                entry[1](loader.exec_module, module)
            entry = _pending.pop(name, None)
            if entry is not None:
                entry[0](module)

    def _patch_loaded():
        # A module that reached sys.modules some other way, for example
        # through a finder placed ahead of this one, is patched on the next
        # import.
        for name in list(_pending):
            mod = sys.modules.get(name)
            if mod is None or _initializing(mod) or getattr(getattr(mod, "__spec__", None), "name", None) != name:
                continue
            entry = _pending.pop(name, None)
            if entry is not None:
                entry[0](mod)

    class _PatchFinder:
        def find_spec(self, fullname, path=None, target=None):
            if fullname not in _pending:
                if _pending:
                    _patch_loaded()
                return None
            spec = None
            for finder in list(sys.meta_path):
                if finder is self:
                    continue
                find_spec = getattr(finder, "find_spec", None)
                if find_spec is None:
                    continue
                spec = find_spec(fullname, path, target)
                if spec is not None:
                    break
            if spec is not None and fullname in _pending:
                loader = spec.loader
                if loader is not None and hasattr(loader, "exec_module") and not isinstance(loader, _PatchLoader):
                    spec.loader = _PatchLoader(loader, fullname)
            return spec

    _finder = _PatchFinder()

    def _preload(*names):
        if _eager:
            for name in names:
                __import__(name)

    def _on_import(name, patch, around=None):
        """Call patch(module) once the named module has been imported.

        A module that is already loaded is patched now and the result is
        True. Otherwise the patch runs as part of the import, before the
        importing code can use the module. around(exec_module, module), when
        given, runs the module in place of its loader.
        """
        mod = sys.modules.get(name)
        if mod is not None and not _initializing(mod):
            patch(mod)
            return True
        _pending[name] = (patch, around)
        if _finder not in sys.meta_path:
            sys.meta_path.insert(0, _finder)
        return False

    # ------------------------------------------------------------------ clock
    _clock_ns = _parse_rfc3339_ns(os.environ.get("DOPPEL_CLOCK", ""))
    _clock_lock = _allocate_lock()
    _clock_fd = None
    _clock_base_ns = _parse_rfc3339_ns(os.environ.get("DOPPEL_CLOCK_BASE", ""))
    try:
        _clock_step_ms = int(os.environ.get("DOPPEL_CLOCK_STEP_MS", "") or "0")
    except ValueError:
        _clock_step_ms = 0
    _clock_file = os.environ.get("DOPPEL_CLOCK_FILE", "")
    _request_driven = False
    _pread = getattr(os, "pread", None)

    if _clock_ns is not None and _clock_file and _clock_step_ms > 0 and _clock_base_ns is not None:
        try:
            _clock_fd = os.open(_clock_file, os.O_RDONLY | getattr(os, "O_BINARY", 0))
        except OSError:
            _clock_fd = None

    def _read_clock_file_locked():
        nonlocal _clock_ns, _clock_fd
        if _clock_fd is None:
            return
        try:
            for _ in range(8):
                if _pread is not None:
                    a = _pread(_clock_fd, 8, 0)
                    b = _pread(_clock_fd, 8, 0)
                else:
                    os.lseek(_clock_fd, 0, os.SEEK_SET)
                    a = os.read(_clock_fd, 8)
                    os.lseek(_clock_fd, 0, os.SEEK_SET)
                    b = os.read(_clock_fd, 8)
                if len(a) != 8 or len(b) != 8:
                    return
                if a == b:
                    ns = int.from_bytes(a, "little", signed=True)
                    if ns > _clock_ns:
                        _clock_ns = ns
                    return
        except OSError:
            _clock_fd = None

    def _now_ns():
        with _clock_lock:
            if not _request_driven and _clock_fd is not None:
                _read_clock_file_locked()
            return _clock_ns

    def _clock_request(number):
        nonlocal _clock_ns, _request_driven
        if _clock_ns is None or _clock_base_ns is None or _clock_step_ms <= 0:
            return
        head = number.split(".", 1)[0]
        try:
            n = int(head, 10)
        except ValueError:
            return
        if n < 0:
            return
        target = _clock_base_ns + n * _clock_step_ms * 1_000_000
        with _clock_lock:
            _request_driven = True
            if target > _clock_ns:
                _clock_ns = target

    if _clock_ns is not None:
        _now_ns()

        _real_time = _time_mod.time
        _real_time_ns = _time_mod.time_ns
        _real_gmtime = _time_mod.gmtime
        _real_localtime = _time_mod.localtime
        _real_ctime = _time_mod.ctime
        _real_asctime = _time_mod.asctime
        _real_strftime = _time_mod.strftime

        def _time():
            return _now_ns() / 1_000_000_000.0

        def _time_ns():
            return _now_ns()

        # logging.Formatter stores its converter on the class. Like the
        # builtins, these callables must not bind the formatter as self.
        class _TimeConverter:
            def __init__(self, convert):
                self.convert = convert

            def __call__(self, secs=None):
                if secs is None:
                    secs = _now_ns() // 1_000_000_000
                return self.convert(secs)

        _localtime = _TimeConverter(_real_localtime)

        def _ctime(secs=None):
            if secs is None:
                secs = _now_ns() // 1_000_000_000
            return _real_ctime(secs)

        def _asctime(t=None):
            if t is None:
                t = _localtime()
            return _real_asctime(t)

        def _strftime(fmt, t=None):
            if t is None:
                t = _localtime()
            return _real_strftime(fmt, t)

        _time_mod.time = _time
        _time_mod.time_ns = _time_ns
        _time_mod.gmtime = _TimeConverter(_real_gmtime)
        _time_mod.localtime = _localtime
        _time_mod.ctime = _ctime
        _time_mod.asctime = _asctime
        _time_mod.strftime = _strftime

        _sqlite3_sync = None

        def _patch_datetime(_datetime_mod):
            nonlocal _sqlite3_sync
            _RealDate = _datetime_mod.date
            _RealDatetime = _datetime_mod.datetime
            _utc_tz = _datetime_mod.timezone.utc

            def _wrap_date(d):
                if type(d) is _RealDate:
                    return _DoppelDate(d.year, d.month, d.day)
                return d

            def _wrap_datetime(dt):
                if type(dt) is _RealDatetime:
                    return _DoppelDatetime(
                        dt.year,
                        dt.month,
                        dt.day,
                        dt.hour,
                        dt.minute,
                        dt.second,
                        dt.microsecond,
                        dt.tzinfo,
                        fold=dt.fold,
                    )
                return dt

            def _dt_from_ns(ns, tz=None):
                sec, rem = divmod(ns, 1_000_000_000)
                return _RealDatetime.fromtimestamp(sec, tz=tz).replace(microsecond=rem // 1000)

            class _DateMeta(type):
                def __instancecheck__(cls, inst):
                    return isinstance(inst, _RealDate) if cls is _DoppelDate else super().__instancecheck__(inst)

                def __subclasscheck__(cls, sub):
                    return issubclass(sub, _RealDate) if cls is _DoppelDate else super().__subclasscheck__(sub)

            class _DatetimeMeta(type):
                def __instancecheck__(cls, inst):
                    return isinstance(inst, _RealDatetime) if cls is _DoppelDatetime else super().__instancecheck__(inst)

                def __subclasscheck__(cls, sub):
                    return issubclass(sub, _RealDatetime) if cls is _DoppelDatetime else super().__subclasscheck__(sub)

            class _DoppelDate(_RealDate, metaclass=_DateMeta):
                @classmethod
                def today(cls):
                    d = _dt_from_ns(_now_ns()).date()
                    return cls(d.year, d.month, d.day)

                def __add__(self, other):
                    r = super().__add__(other)
                    return _wrap_date(r) if type(self) is _DoppelDate else r

                def __radd__(self, other):
                    r = super().__radd__(other)
                    return _wrap_date(r) if type(self) is _DoppelDate else r

                def __sub__(self, other):
                    r = super().__sub__(other)
                    return _wrap_date(r) if type(self) is _DoppelDate else r

                def replace(self, *args, **kwargs):
                    r = super().replace(*args, **kwargs)
                    return _wrap_date(r) if type(self) is _DoppelDate else r

            _DoppelDate.__module__ = "datetime"
            _DoppelDate.__name__ = "date"
            _DoppelDate.__qualname__ = "date"

            class _DoppelDatetime(_RealDatetime, metaclass=_DatetimeMeta):
                @classmethod
                def now(cls, tz=None):
                    dt = _dt_from_ns(_now_ns(), tz=tz)
                    return cls(dt.year, dt.month, dt.day, dt.hour, dt.minute, dt.second, dt.microsecond, dt.tzinfo, fold=dt.fold)

                @classmethod
                def utcnow(cls):
                    dt = _dt_from_ns(_now_ns(), tz=_utc_tz).replace(tzinfo=None)
                    return cls(dt.year, dt.month, dt.day, dt.hour, dt.minute, dt.second, dt.microsecond)

                @classmethod
                def today(cls):
                    dt = _dt_from_ns(_now_ns(), tz=None)
                    return cls(dt.year, dt.month, dt.day, dt.hour, dt.minute, dt.second, dt.microsecond, fold=dt.fold)

                def __add__(self, other):
                    r = super().__add__(other)
                    return _wrap_datetime(r) if type(self) is _DoppelDatetime else r

                def __radd__(self, other):
                    r = super().__radd__(other)
                    return _wrap_datetime(r) if type(self) is _DoppelDatetime else r

                def __sub__(self, other):
                    r = super().__sub__(other)
                    return _wrap_datetime(r) if type(self) is _DoppelDatetime else r

                def replace(self, *args, **kwargs):
                    r = super().replace(*args, **kwargs)
                    return _wrap_datetime(r) if type(self) is _DoppelDatetime else r

                def astimezone(self, tz=None):
                    r = super().astimezone(tz)
                    return _wrap_datetime(r) if type(self) is _DoppelDatetime else r

                def date(self):
                    return _wrap_date(super().date())

            _DoppelDatetime.__module__ = "datetime"
            _DoppelDatetime.__name__ = "datetime"
            _DoppelDatetime.__qualname__ = "datetime"

            def _reduce_real_date(obj):
                r = _RealDate.__reduce_ex__(obj, 4)
                return (_DoppelDate,) + r[1:]

            def _reduce_real_datetime(obj):
                r = _RealDatetime.__reduce_ex__(obj, 4)
                return (_DoppelDatetime,) + r[1:]

            import copyreg

            copyreg.pickle(_RealDate, _reduce_real_date)
            copyreg.pickle(_RealDatetime, _reduce_real_datetime)

            def _sync_sqlite3_adapters(mod):
                if not (hasattr(mod, "adapters") and hasattr(mod, "register_adapter") and hasattr(mod, "PrepareProtocol")):
                    return
                proto = mod.PrepareProtocol
                pairs = ((_RealDate, _DoppelDate), (_RealDatetime, _DoppelDatetime))
                for a_cls, b_cls in pairs:
                    adp_a = mod.adapters.get((a_cls, proto))
                    adp_b = mod.adapters.get((b_cls, proto))
                    if adp_a is not None and adp_b is None:
                        mod.adapters[(b_cls, proto)] = adp_a
                    elif adp_b is not None and adp_a is None:
                        mod.adapters[(a_cls, proto)] = adp_b
                if not hasattr(mod, "_doppel_real_register_adapter"):
                    orig_reg = mod.register_adapter
                    mod._doppel_real_register_adapter = orig_reg

                    def _doppel_register_adapter(type_, converter):
                        orig_reg(type_, converter)
                        for a_cls, b_cls in pairs:
                            if type_ is a_cls:
                                orig_reg(b_cls, converter)
                            elif type_ is b_cls:
                                orig_reg(a_cls, converter)

                    mod.register_adapter = _doppel_register_adapter
                    pkg = sys.modules.get("sqlite3")
                    if pkg is not None and pkg is not mod and getattr(pkg, "register_adapter", None) is orig_reg:
                        pkg._doppel_real_register_adapter = orig_reg
                        pkg.register_adapter = _doppel_register_adapter

            _sqlite3_sync = _sync_sqlite3_adapters
            _datetime_mod.date = _DoppelDate
            _datetime_mod.datetime = _DoppelDatetime

        def _patch_sqlite3(mod):
            if _sqlite3_sync is None:
                __import__("datetime")
            if _sqlite3_sync is not None:
                _sqlite3_sync(mod)

        # sqlite3.dbapi2 imports datetime itself, so it is watched from the
        # start rather than from the datetime patch.
        _preload("datetime")
        _on_import("datetime", _patch_datetime)
        if _on_import("sqlite3.dbapi2", _patch_sqlite3):
            _sqlite3_pkg = sys.modules.get("sqlite3")
            if _sqlite3_pkg is not None:
                _patch_sqlite3(_sqlite3_pkg)

    # ------------------------------------------------------------- randomness
    _initial_process_key = os.environ.get("DOPPEL_SEED")
    _current_process_key = _initial_process_key
    _initial_hashseed = os.environ.get("PYTHONHASHSEED")
    _current_hashseed = _initial_hashseed
    _streams_setting = os.environ.get("DOPPEL_STREAMS") or "file"
    # Created with the http.server patch, the only code that sets it.
    _request_var = None
    _request_streams_enabled = _initial_process_key is not None and _streams_setting != "process"
    _by_site = _initial_process_key is not None and _streams_setting == "file"

    try:
        _start_cwd = os.path.abspath(os.getcwd())
    except OSError:
        _start_cwd = ""

    _stdlib_dirs = None

    def _get_stdlib_dirs():
        nonlocal _stdlib_dirs
        dirs = _stdlib_dirs
        if dirs is None:
            import sysconfig

            dirs = []
            for _d in (
                os.path.dirname(os.__file__),
                sysconfig.get_path("stdlib"),
                sysconfig.get_path("platstdlib"),
            ):
                if _d:
                    # Relative paths resolve against the starting directory,
                    # as they did when this list was built at startup.
                    if not os.path.isabs(_d) and _start_cwd:
                        _d = os.path.join(_start_cwd, _d)
                    _nd = os.path.normcase(os.path.abspath(_d))
                    if _nd not in dirs:
                        dirs.append(_nd)
            _stdlib_dirs = dirs
        return dirs

    _self_norm = os.path.normcase(os.path.abspath(__file__))
    _site_cache = {}
    _site_cache_lock = _allocate_lock()

    def _is_stdlib_file(filename):
        if filename.startswith("<frozen"):
            return True
        norm = os.path.normcase(os.path.abspath(filename)) if os.path.isabs(filename) else ""
        if norm == _self_norm:
            return True
        if not norm:
            return False
        if "site-packages" in norm or "dist-packages" in norm:
            return False
        for sdir in _get_stdlib_dirs():
            if norm == sdir or norm.startswith(sdir + os.sep):
                return True
        return False

    def _site_of(filename):
        if not os.path.isabs(filename):
            return filename.replace("\\", "/")
        norm_slashes = filename.replace("\\", "/")
        parts = [p for p in norm_slashes.split("/") if p]
        for marker in ("site-packages", "dist-packages"):
            if marker in parts:
                idx = len(parts) - 1 - parts[::-1].index(marker)
                if idx < len(parts) - 1:
                    return "site-packages/" + "/".join(parts[idx + 1 :])
        if _start_cwd:
            try:
                rel = os.path.relpath(filename, _start_cwd)
                if not os.path.isabs(rel):
                    return rel.replace("\\", "/")
            except ValueError:
                pass
        return norm_slashes

    def _caller_site():
        try:
            frame = sys._getframe(1)
        except (AttributeError, ValueError):
            return ""
        while frame is not None:
            fn = frame.f_code.co_filename
            if fn and not _is_stdlib_file(fn):
                with _site_cache_lock:
                    cached = _site_cache.get(fn)
                if cached is None:
                    cached = _site_of(fn)
                    with _site_cache_lock:
                        _site_cache[fn] = cached
                return cached
            frame = frame.f_back
        return ""

    _process_stream = _Stream(_current_process_key) if _current_process_key is not None else None
    _process_sites = {}
    _process_sites_lock = _allocate_lock()

    def _current_stream():
        req = _request_var.get() if _request_streams_enabled and _request_var is not None else None
        site = _caller_site() if _by_site else ""
        if req is not None:
            if not site:
                return req.stream
            with req.lock:
                st = req.sites.get(site)
                if st is None:
                    st = _Stream(f"{req.key}#{site}")
                    req.sites[site] = st
                return st
        if not site:
            return _process_stream
        with _process_sites_lock:
            st = _process_sites.get(site)
            if st is None:
                st = _Stream(f"{_current_process_key}#{site}")
                _process_sites[site] = st
            return st

    if _initial_process_key is not None:
        def _urandom(n):
            if not isinstance(n, int):
                raise TypeError("an integer is required")
            if n < 0:
                raise ValueError("negative argument not allowed")
            return _current_stream().read(n)

        os.urandom = _urandom

        _stream_state_lock = _allocate_lock()
        _stream_state_hashes = _collections.deque(maxlen=256)

        def _patch_random(_random_mod):
            _random_mod._urandom = _urandom
            _RealRandom = _random_mod.Random
            _inst = None

            class _StreamState(tuple):
                def __new__(cls, items, owner=None):
                    obj = super().__new__(cls, items)
                    obj._owner = owner
                    return obj

                def __reduce__(self):
                    return (tuple, (tuple(self),))

            def _random_uid(obj):
                uid = getattr(obj, "_doppel_uid", None)
                if uid is None:
                    uid = object()
                    obj._doppel_uid = uid
                return uid

            def _state_digest(state):
                if isinstance(state, tuple) and len(state) == 3:
                    try:
                        return _sha256_digest(repr(tuple(state)).encode("ascii"))
                    except Exception:
                        return None
                return None

            def _is_own_stream_state(owner, state):
                if isinstance(state, _StreamState):
                    return state._owner is owner
                d = _state_digest(state)
                if d is None:
                    return False
                with _stream_state_lock:
                    return (owner, d) in _stream_state_hashes

            class _DoppelRandom(_RealRandom):
                def __init__(self, x=None):
                    super().__init__(x)

                def _use_stream(self):
                    return not getattr(self, "_doppel_explicit", False)

                def seed(self, a=None, version=2):
                    initializing = not hasattr(self, "_doppel_explicit")
                    if a is None:
                        was_explicit = getattr(self, "_doppel_explicit", False)
                        self._doppel_explicit = False
                        self.gauss_next = None
                        if initializing:
                            _RealRandom.seed(self, 0)
                            return
                        if not was_explicit:
                            st = _current_stream()
                            with st._lock:
                                st._mt_unlocked(_RealRandom).seed(st._read_unlocked(32))
                        return
                    res = super().seed(a, version)
                    self._doppel_explicit = True
                    return res

                def random(self):
                    if not self._use_stream():
                        return super().random()
                    st = _current_stream()
                    with st._lock:
                        return st._mt_unlocked(_RealRandom).random()

                def gauss(self, *args, **kwargs):
                    if not self._use_stream():
                        return super().gauss(*args, **kwargs)
                    st = _current_stream()
                    with st._lock:
                        return st._mt_unlocked(_RealRandom).gauss(*args, **kwargs)

                def getrandbits(self, k):
                    if not self._use_stream():
                        return super().getrandbits(k)
                    st = _current_stream()
                    with st._lock:
                        return st._mt_unlocked(_RealRandom).getrandbits(k)

                def randbytes(self, n):
                    if not self._use_stream():
                        return super().randbytes(n)
                    st = _current_stream()
                    with st._lock:
                        return st._mt_unlocked(_RealRandom).randbytes(n)

                def getstate(self):
                    if not self._use_stream():
                        return super().getstate()
                    st = _current_stream()
                    with st._lock:
                        res = st._mt_unlocked(_RealRandom).getstate()
                    owner = _random_uid(self)
                    d = _state_digest(res)
                    if d is not None:
                        with _stream_state_lock:
                            _stream_state_hashes.append((owner, d))
                    return _StreamState(res, owner)

                def setstate(self, state):
                    own_stream = _is_own_stream_state(_random_uid(self), state)
                    if self._use_stream():
                        if own_stream:
                            st = _current_stream()
                            with st._lock:
                                return st._mt_unlocked(_RealRandom).setstate(state)
                        res = super().setstate(state)
                        self._doppel_explicit = True
                        return res
                    if self is _inst and own_stream:
                        st = _current_stream()
                        with st._lock:
                            res = st._mt_unlocked(_RealRandom).setstate(state)
                        self._doppel_explicit = False
                        self.gauss_next = None
                        return res
                    return super().setstate(state)

                def __setstate__(self, state):
                    res = super().setstate(state)
                    self._doppel_explicit = True
                    return res

                def __reduce__(self):
                    return (self.__class__, (), tuple(self.getstate()))

            _DoppelRandom.__module__ = "random"
            _DoppelRandom.__name__ = "Random"
            _DoppelRandom.__qualname__ = "Random"
            import copyreg

            copyreg.pickle(_RealRandom, lambda obj: (_DoppelRandom, (), tuple(_RealRandom.getstate(obj))))

            _inst = _DoppelRandom()
            _random_mod._inst = _inst
            for _attr in getattr(_random_mod, "__all__", ()):
                if _attr not in ("Random", "SystemRandom") and hasattr(_inst, _attr):
                    setattr(_random_mod, _attr, getattr(_inst, _attr))
            _random_mod.Random = _DoppelRandom

        _preload("random")
        _on_import("random", _patch_random)

    # -------------------------------------------------------------- fixed pid
    _real_getpid = os.getpid
    _real_getppid = os.getppid
    _real_kill = os.kill
    _real_killpg = getattr(os, "killpg", None)
    _real_pid = _real_getpid()
    _real_ppid = _real_getppid()
    _fixed_pid = _real_pid
    _fixed_ppid = None
    _parent_var = "DOPPEL_INTERNAL_PARENT_PID"
    _child_refs = []
    _child_refs_lock = _allocate_lock()
    _child_counts = {}
    _child_counts_lock = _allocate_lock()

    if _initial_process_key is not None:
        _fixed_pid = _fixed_pid_for(_initial_process_key)
        sys._doppel_real_pid = _real_pid

        _raw_parent = os.environ.pop(_parent_var, "")
        if ":" in _raw_parent:
            _parts = _raw_parent.split(":", 1)
            try:
                _fp, _rp = int(_parts[0]), int(_parts[1])
                if _fp > 0 and _rp == _real_ppid:
                    _fixed_ppid = _fp
            except ValueError:
                pass

        def _getpid():
            return _fixed_pid

        def _getppid():
            return _fixed_ppid if _fixed_ppid is not None else _real_getppid()

        def _is_live_child(abs_pid):
            with _child_refs_lock:
                kept = []
                found = False
                for ref in _child_refs:
                    p = ref()
                    if p is not None and p.returncode is None:
                        kept.append(ref)
                        if p.pid == abs_pid:
                            found = True
                _child_refs[:] = kept
                return found

        def _to_real_pid(pid):
            if not isinstance(pid, int):
                return pid
            abs_pid = abs(pid)
            if _is_live_child(abs_pid):
                return pid
            sign = -1 if pid < 0 else 1
            if abs_pid == _fixed_pid:
                return sign * _real_pid
            if _fixed_ppid is not None and abs_pid == _fixed_ppid:
                return sign * _real_ppid
            return pid

        def _kill(pid, sig):
            return _real_kill(_to_real_pid(pid), sig)

        os.getpid = _getpid
        os.getppid = _getppid
        os.kill = _kill
        if _real_killpg is not None:
            def _killpg(pgid, sig):
                return _real_killpg(_to_real_pid(pgid), sig)
            os.killpg = _killpg

        _real_getpgid = getattr(os, "getpgid", None)
        if _real_getpgid is not None:
            def _getpgid(pid):
                return _real_getpgid(_to_real_pid(pid))
            os.getpgid = _getpgid

        _real_getsid = getattr(os, "getsid", None)
        if _real_getsid is not None:
            def _getsid(pid):
                return _real_getsid(_to_real_pid(pid))
            os.getsid = _getsid

        _real_setpgid = getattr(os, "setpgid", None)
        if _real_setpgid is not None:
            def _setpgid(pid, pgrp):
                return _real_setpgid(_to_real_pid(pid), _to_real_pid(pgrp))
            os.setpgid = _setpgid

        # -------------------------------------------- child processes & fork
        def _program_name(prog):
            name = os.path.basename(os.fspath(prog))
            if isinstance(name, bytes):
                name = os.fsdecode(name)
            low = name.lower()
            for ext in (".exe", ".cmd", ".bat"):
                if low.endswith(ext):
                    low = low[: -len(ext)]
                    break
            return low or "program"

        def _derive_child_env(prog_name, caller_env):
            req = _request_var.get() if _request_streams_enabled and _request_var is not None else None
            if req is not None:
                base_key = req.key
                with req.lock:
                    n = req.counts.get(prog_name, 0) + 1
                    req.counts[prog_name] = n
            else:
                base_key = _current_process_key
                with _child_counts_lock:
                    n = _child_counts.get(prog_name, 0) + 1
                    _child_counts[prog_name] = n

            out_env = dict(os.environ if caller_env is None else caller_env)
            cur_seed = out_env.get("DOPPEL_SEED")
            if cur_seed in (None, _initial_process_key, _current_process_key):
                child_seed = f"{base_key}/{prog_name}.{n}"
                out_env["DOPPEL_SEED"] = child_seed
                cur_hs = out_env.get("PYTHONHASHSEED")
                if cur_hs in (None, _initial_hashseed, _current_hashseed):
                    out_env["PYTHONHASHSEED"] = str(_fnv1a_32(child_seed.encode("utf-8")))
            if "DOPPEL_STREAMS" not in out_env and _streams_setting:
                out_env["DOPPEL_STREAMS"] = _streams_setting
            out_env[_parent_var] = f"{_fixed_pid}:{_real_pid}"
            return out_env

        _in_popen_local = _thread._local()
        _real_fork_exec = None
        _doppel_fork_exec = None

        def _patch_subprocess(_subprocess_mod):
            _real_popen_init = _subprocess_mod.Popen.__init__

            def _doppel_popen_init(self, args, *rest, **kwargs):
                executable = rest[1] if len(rest) > 1 else kwargs.get("executable")
                shell = bool(rest[7] if len(rest) > 7 else kwargs.get("shell", False))
                if len(rest) > 9:
                    caller_env = rest[9]
                else:
                    caller_env = kwargs.get("env")

                if not isinstance(args, (str, bytes, os.PathLike, list, tuple)):
                    args = list(args)

                if shell:
                    prog_name = "cmd" if os.name == "nt" else "sh"
                elif executable is not None:
                    prog_name = _program_name(executable)
                elif isinstance(args, (str, bytes, os.PathLike)):
                    prog_name = _program_name(args)
                elif args:
                    prog_name = _program_name(args[0])
                else:
                    prog_name = "program"

                out_env = _derive_child_env(prog_name, caller_env)

                if len(rest) > 9:
                    rest_list = list(rest)
                    rest_list[9] = out_env
                    rest = tuple(rest_list)
                else:
                    kwargs["env"] = out_env

                _in_popen_local.depth = getattr(_in_popen_local, "depth", 0) + 1
                try:
                    _real_popen_init(self, args, *rest, **kwargs)
                finally:
                    _in_popen_local.depth -= 1
                if isinstance(getattr(self, "pid", None), int):
                    with _child_refs_lock:
                        _child_refs.append(_weakref.ref(self))

            _subprocess_mod.Popen.__init__ = _doppel_popen_init
            # subprocess binds fork_exec when it is imported. It keeps the
            # original, as it did when the shim imported subprocess first.
            if _doppel_fork_exec is not None and getattr(_subprocess_mod, "_fork_exec", None) is _doppel_fork_exec:
                _subprocess_mod._fork_exec = _real_fork_exec

        if os.name == "nt":
            try:
                import _winapi as _winapi_mod
            except ImportError:
                _winapi_mod = None
            if _winapi_mod is not None:
                _real_open_process = _winapi_mod.OpenProcess
                _real_create_process = _winapi_mod.CreateProcess

                def _doppel_open_process(desired_access, inherit_handle, process_id):
                    return _real_open_process(desired_access, inherit_handle, _to_real_pid(process_id))

                def _first_win_cmd_token(cmd_line):
                    s = (cmd_line or "").lstrip()
                    if not s:
                        return ""
                    if s.startswith('"'):
                        end = s.find('"', 1)
                        return s[1:end] if end > 0 else s[1:]
                    return s.split(None, 1)[0]

                def _doppel_create_process(
                    application_name,
                    command_line,
                    proc_attrs,
                    thread_attrs,
                    inherit_handles,
                    creation_flags,
                    env_mapping,
                    current_directory,
                    startup_info,
                ):
                    if getattr(_in_popen_local, "depth", 0) == 0:
                        prog = application_name or _first_win_cmd_token(command_line) or "program"
                        env_mapping = _derive_child_env(_program_name(prog), env_mapping)
                    return _real_create_process(
                        application_name,
                        command_line,
                        proc_attrs,
                        thread_attrs,
                        inherit_handles,
                        creation_flags,
                        env_mapping,
                        current_directory,
                        startup_info,
                    )

                _winapi_mod.OpenProcess = _doppel_open_process
                _winapi_mod.CreateProcess = _doppel_create_process
        else:
            def _patch_posixsubprocess(_posixsub_mod):
                nonlocal _real_fork_exec, _doppel_fork_exec
                if not hasattr(_posixsub_mod, "fork_exec"):
                    return
                _real_fork_exec = _posixsub_mod.fork_exec

                def _doppel_fork_exec(*fe_args):
                    if getattr(_in_popen_local, "depth", 0) == 0 and len(fe_args) >= 6:
                        argv = fe_args[0]
                        exec_list = fe_args[1]
                        env_list = fe_args[5]
                        if isinstance(exec_list, (list, tuple)) and exec_list:
                            prog_name = _program_name(exec_list[0])
                        elif isinstance(argv, (list, tuple)) and argv:
                            prog_name = _program_name(argv[0])
                        else:
                            prog_name = "program"
                        if env_list is None:
                            caller_env = None
                        else:
                            caller_env = {}
                            for item in env_list:
                                raw = os.fsencode(item)
                                if b"=" in raw:
                                    k, v = raw.split(b"=", 1)
                                    caller_env[os.fsdecode(k)] = os.fsdecode(v)
                        out_env = _derive_child_env(prog_name, caller_env)
                        new_env_list = [os.fsencode(k) + b"=" + os.fsencode(v) for k, v in out_env.items()]
                        fe_args = fe_args[:5] + (new_env_list,) + fe_args[6:]
                    return _real_fork_exec(*fe_args)

                _posixsub_mod.fork_exec = _doppel_fork_exec

            if _eager:
                try:
                    __import__("_posixsubprocess")
                except ImportError:
                    pass
            _on_import("_posixsubprocess", _patch_posixsubprocess)

            def _make_posix_spawn(real_fn):
                def _doppel_posix_spawn(path, argv, env, *rest, **kwargs):
                    if getattr(_in_popen_local, "depth", 0) == 0:
                        norm_env = None if env is None else {os.fsdecode(k): os.fsdecode(v) for k, v in env.items()}
                        env = _derive_child_env(_program_name(path), norm_env)
                    return real_fn(path, argv, env, *rest, **kwargs)

                return _doppel_posix_spawn

            for _spawn_name in ("posix_spawn", "posix_spawnp"):
                _real_spawn = getattr(os, _spawn_name, None)
                if _real_spawn is not None:
                    setattr(os, _spawn_name, _make_posix_spawn(_real_spawn))

        _preload("subprocess")
        _on_import("subprocess", _patch_subprocess)

    # ---------------------------------------------- per-request HTTP tracking
    def _patch_http_server(_http_server):
        nonlocal _request_var
        import contextvars
        import re

        _request_var = contextvars.ContextVar("_doppel_request", default=None)

        _REQ_NUM_RE = re.compile(r"^\d+(?:\.[wp]\d+)?$")
        _real_parse_request = _http_server.BaseHTTPRequestHandler.parse_request
        _real_handle_one_request = _http_server.BaseHTTPRequestHandler.handle_one_request
        _real_handle = _http_server.BaseHTTPRequestHandler.handle
        _real_finish = _http_server.BaseHTTPRequestHandler.finish

        def _reset_req_token(handler):
            tok = getattr(handler, "_doppel_ctx_token", None)
            if tok is not None:
                handler._doppel_ctx_token = None
                try:
                    _request_var.reset(tok)
                except ValueError:
                    pass

        def _doppel_parse_request(self):
            _reset_req_token(self)
            ok = _real_parse_request(self)
            if not ok:
                return False
            headers = getattr(self, "headers", None)
            if headers is not None:
                req_num = headers.get("Doppel-Request")
                while "Doppel-Request" in headers:
                    del headers["Doppel-Request"]
                if req_num and _REQ_NUM_RE.match(req_num):
                    _clock_request(req_num)
                    if _request_streams_enabled:
                        state = _RequestState(f"{_current_process_key}/request/{req_num}")
                        self._doppel_ctx_token = _request_var.set(state)
            return True

        def _doppel_handle_one_request(self):
            try:
                return _real_handle_one_request(self)
            finally:
                _reset_req_token(self)

        def _doppel_handle(self):
            try:
                return _real_handle(self)
            finally:
                _reset_req_token(self)

        def _doppel_finish(self):
            try:
                return _real_finish(self)
            finally:
                _reset_req_token(self)

        _http_server.BaseHTTPRequestHandler.parse_request = _doppel_parse_request
        _http_server.BaseHTTPRequestHandler.handle_one_request = _doppel_handle_one_request
        _http_server.BaseHTTPRequestHandler.handle = _doppel_handle
        _http_server.BaseHTTPRequestHandler.finish = _doppel_finish

    _preload("http.server")
    _on_import("http.server", _patch_http_server)

    # --------------------------- outbound routing, real hosts & app socket
    _socket_mod = None
    _ssl_mod = None
    _RealSocket = None
    _DoppelSocket = None
    _real_getaddrinfo = None
    _real_socket_close = None
    _real_wrap_socket = None
    _real_load_default_certs = None
    _real_set_default_verify_paths = None
    _real_wrap_bio = None
    _real_ssl_connect = None
    _real_ssl_connect_ex = None

    _outbound_proxy = os.environ.get("DOPPEL_OUTBOUND_PROXY", "")
    _app_socket = os.environ.get("DOPPEL_APP_SOCKET", "")
    _app_port_raw = os.environ.get("DOPPEL_PORT", "")
    _app_port = int(_app_port_raw) if _app_port_raw.isdigit() else None
    _in_container = os.environ.get("DOPPEL_INTERNAL_CONTAINER") == "1"

    def _bare_host(host):
        s = str(host or "").strip().lower()
        if s.startswith("[") and s.endswith("]"):
            s = s[1:-1]
        return s.rstrip(".")

    def _parse_host_port(spec):
        s = spec.strip()
        if not s:
            return None
        if s.startswith("["):
            end = s.find("]")
            if end < 0 or end + 2 > len(s) or s[end + 1] != ":":
                return None
            h, p_s = s[1:end], s[end + 2 :]
        else:
            colon = s.rfind(":")
            if colon < 0:
                return None
            h, p_s = s[:colon], s[colon + 1 :]
        if not p_s.isdigit():
            return None
        return _bare_host(h), int(p_s)

    _app_host = _bare_host(os.environ.get("DOPPEL_OUTBOUND_APP_HOST", ""))
    _exact_routes = {}
    _pattern_routes = []
    for _entry in os.environ.get("DOPPEL_OUTBOUND_ROUTES", "").split(","):
        if "=" not in _entry:
            continue
        _lhs, _rhs = _entry.split("=", 1)
        _src = _parse_host_port(_lhs)
        _dst = _parse_host_port(_rhs)
        if _src is None or _dst is None:
            continue
        _sname, _sport = _src
        if "*" in _sname.split("."):
            _pattern_routes.append((_sname.split("."), _sport, _dst))
        else:
            _exact_routes[(_sname, _sport)] = _dst

    def _route_for(host, port):
        b = _bare_host(host)
        exact = _exact_routes.get((b, port))
        if exact is not None:
            return exact
        labels = b.split(".")
        for pat_labels, pat_port, dst in _pattern_routes:
            if pat_port == port and len(pat_labels) == len(labels):
                if all(lbl != "" and (pl == "*" or pl == lbl) for pl, lbl in zip(pat_labels, labels)):
                    return dst
        return None

    _raw_no_proxy = os.environ["NO_PROXY"] if "NO_PROXY" in os.environ else os.environ.get("no_proxy", "")
    _no_proxy_entries = []
    for _h in _raw_no_proxy.split(","):
        _h = _h.strip().lower()
        if not _h:
            continue
        if _h.startswith("*."):
            _h = _h[2:]
        elif _h.startswith("."):
            _h = _h[1:]
        if _h.startswith("[") and "]" in _h:
            _h = _h[1 : _h.find("]")]
        elif ":" in _h and _h.rsplit(":", 1)[1].isdigit():
            _h = _h.rsplit(":", 1)[0]
        if _h:
            _no_proxy_entries.append(_h)

    def _is_ip_literal(host):
        for fam in (_socket_mod.AF_INET, _socket_mod.AF_INET6):
            try:
                _socket_mod.inet_pton(fam, host)
                return True
            except OSError:
                pass
        return False

    def _is_loopback_host(host):
        b = _bare_host(host)
        if not b or b == "localhost" or b.endswith(".localhost") or b in ("::1", "::", "0.0.0.0"):
            return True
        if b.startswith("127.") and _is_ip_literal(b):
            return True
        if b.startswith("::ffff:") and _is_ip_literal(b):
            tail = b[7:]
            if tail.startswith("127.") or tail.startswith("7f"):
                return True
        return False

    def _is_local_or_noproxy(host):
        b = _bare_host(host)
        if _is_loopback_host(b):
            return True
        return any(np == "*" or b == np or b.endswith("." + np) for np in _no_proxy_entries)

    def _is_app_self_target(host, port):
        if not _app_socket or _in_container:
            return False
        if _app_port is not None and port == _app_port and _is_loopback_host(host):
            return True
        if _app_host and port == 80 and _bare_host(host) == _app_host:
            return True
        return False

    _ssl_ca_lock = _allocate_lock()
    _ssl_ca_loaded = None

    def _ensure_doppel_ca(ctx):
        nonlocal _ssl_ca_loaded
        ca = os.environ.get("SSL_CERT_FILE") or ""
        if not ca:
            return
        with _ssl_ca_lock:
            if _ssl_ca_loaded is None:
                import weakref

                _ssl_ca_loaded = weakref.WeakKeyDictionary()
            try:
                if _ssl_ca_loaded.get(ctx) == ca:
                    return
            except TypeError:
                return
            try:
                ctx.load_verify_locations(cafile=ca)
            except _ssl_mod.SSLError as exc:
                if "ALREADY_IN_HASH_TABLE" not in str(exc).upper():
                    return
            except OSError:
                return
            try:
                _ssl_ca_loaded[ctx] = ca
            except TypeError:
                pass

    def _doppel_set_default_verify_paths(self):
        _real_set_default_verify_paths(self)
        _ensure_doppel_ca(self)

    def _doppel_wrap_socket(self, sock, server_side=False, do_handshake_on_connect=True, suppress_ragged_eofs=True, server_hostname=None, session=None):
        if isinstance(server_hostname, str) and server_hostname.endswith("."):
            server_hostname = server_hostname.rstrip(".")
        if not server_side and self.verify_mode != _ssl_mod.CERT_NONE:
            _ensure_doppel_ca(self)
        return _real_wrap_socket(
            self,
            sock,
            server_side=server_side,
            do_handshake_on_connect=do_handshake_on_connect,
            suppress_ragged_eofs=suppress_ragged_eofs,
            server_hostname=server_hostname,
            session=session,
        )

    def _doppel_wrap_bio(self, incoming, outgoing, server_side=False, server_hostname=None, session=None):
        if isinstance(server_hostname, str) and server_hostname.endswith("."):
            server_hostname = server_hostname.rstrip(".")
        if not server_side and self.verify_mode != _ssl_mod.CERT_NONE:
            _ensure_doppel_ca(self)
        return _real_wrap_bio(
            self,
            incoming,
            outgoing,
            server_side=server_side,
            server_hostname=server_hostname,
            session=session,
        )

    def _doppel_ssl_connect(self, addr):
        rewritten, action = _rewrite_connect_addr(self.family, addr)
        if isinstance(action, Exception):
            raise action
        if action == "app":
            raise ConnectionRefusedError(errno.ECONNREFUSED, "cannot connect TLS directly to app socket")
        return _real_ssl_connect(self, rewritten)

    def _doppel_ssl_connect_ex(self, addr):
        rewritten, action = _rewrite_connect_addr(self.family, addr)
        if isinstance(action, Exception):
            return action.errno or errno.ECONNREFUSED
        if action == "app":
            return errno.ECONNREFUSED
        return _real_ssl_connect_ex(self, rewritten)

    _synth_lock = _allocate_lock()
    _synth_next = 0
    _SYNTH_MAX = 2 * 256 * 254
    _synth_fwd = {}
    _synth_rev = {}

    def _alloc_synth_ip(kind, host, port):
        nonlocal _synth_next
        key = (kind, _bare_host(host), int(port))
        with _synth_lock:
            ip = _synth_rev.get(key)
            if ip is not None:
                return ip
            idx = _synth_next
            _synth_next = (idx + 1) % _SYNTH_MAX
            fourth = (idx % 254) + 1
            rem = idx // 254
            third = rem & 0xFF
            second = 18 + (rem >> 8)
            ip = f"198.{second}.{third}.{fourth}"
            old_entry = _synth_fwd.get(ip)
            if old_entry is not None:
                _synth_rev.pop((old_entry[0], _bare_host(old_entry[1]), old_entry[2]), None)
            _synth_fwd[ip] = (kind, host, int(port))
            _synth_rev[key] = ip
            return ip

    def _lookup_synth(ip):
        with _synth_lock:
            return _synth_fwd.get(ip)

    def _parse_proxy_addr():
        if not _outbound_proxy:
            return None
        s = _outbound_proxy
        if "://" in s:
            s = s.split("://", 1)[1]
        s = s.split("/", 1)[0]
        return _parse_host_port(s)

    _proxy_addr = _parse_proxy_addr()

    def _report_blocked(host, port):
        target = f"[{host}]:{port}" if ":" in str(host) else f"{host}:{port}"
        if _proxy_addr is not None:
            s = _RealSocket(_socket_mod.AF_INET, _socket_mod.SOCK_STREAM)
            try:
                s.settimeout(5.0)
                s.connect(_proxy_addr)
                s.sendall(f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n\r\n".encode("ascii", "replace"))
                try:
                    s.recv(1024)
                except OSError:
                    pass
            except OSError:
                pass
            finally:
                try:
                    s.close()
                except OSError:
                    pass
        if _app_host and _bare_host(host) == _app_host:
            why = f"{_app_host} is the app's stable address, which only the app's own processes reach; seed and scenario commands reach the app through DOPPEL_APP_URL"
        else:
            why = "doppel blocks calls to hosts it doesn't fake"
        return ConnectionRefusedError(errno.ECONNREFUSED, f"connect ECONNREFUSED {target} ({why})")

    def _raw_socketpair():
        if hasattr(_socket_mod, "socketpair") and _socket_mod.AF_INET != 0:
            try:
                if os.name != "nt":
                    a, b = _socket_mod.socketpair(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM)
                    a.settimeout(None)
                    b.settimeout(None)
                    return a, b
            except OSError:
                pass
        ls = _RealSocket(_socket_mod.AF_INET, _socket_mod.SOCK_STREAM)
        a = None
        try:
            ls.settimeout(None)
            ls.bind(("127.0.0.1", 0))
            ls.listen(1)
            a = _RealSocket(_socket_mod.AF_INET, _socket_mod.SOCK_STREAM)
            a.settimeout(None)
            a.connect(ls.getsockname())
            b, _ = ls.accept()
            b.settimeout(None)
            return a, b
        except Exception:
            if a is not None:
                try:
                    a.close()
                except Exception:
                    pass
            raise
        finally:
            ls.close()

    _real_os_close = os.close
    _app_bind_lock = _thread.RLock()
    _app_listener_owner = [None, None]
    _detached_win_listeners = {}
    _detached_unix_listeners = {}

    def _release_listener_owner(owns, token):
        if owns and token is not None:
            with _app_bind_lock:
                if _app_listener_owner[1] is token:
                    _app_listener_owner[0] = None
                    _app_listener_owner[1] = None

    def _cleanup_listener_state(state):
        srv, u, lfd, owns, token = state
        state[:] = [None, None, None, False, None]
        if srv is not None:
            try:
                srv.close()
            except Exception:
                pass
        if u is not None:
            try:
                u.close()
            except Exception:
                pass
        if lfd is not None:
            try:
                _real_os_close(lfd)
            except OSError:
                pass
        _release_listener_owner(owns, token)

    def _cleanup_delegate_state(state):
        d, detach_hook = state
        state[:] = [None, None]
        if d is not None:
            try:
                d.close()
            except OSError:
                pass
        if detach_hook is not None:
            try:
                detach_hook()
            except Exception:
                pass

    def _unix_fd_is_app_socket(fd):
        orig_blocking = None
        try:
            st = os.fstat(fd)
            if not stat.S_ISSOCK(st.st_mode):
                return False
            if _socket_mod.getdefaulttimeout() is not None and hasattr(os, "get_blocking"):
                orig_blocking = os.get_blocking(fd)
            tmp = _RealSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM, fileno=fd)
        except OSError:
            return False
        try:
            return tmp.getsockname() == _app_socket
        except OSError:
            return False
        finally:
            try:
                tmp.detach()
            except OSError:
                pass
            if orig_blocking is not None:
                try:
                    os.set_blocking(fd, orig_blocking)
                except OSError:
                    pass

    def _reap_detached_unix_listeners_unlocked():
        for dfd in list(_detached_unix_listeners):
            lfd, _bound_addr, owns, token, dev_ino = _detached_unix_listeners[dfd]
            alive = False
            try:
                st = os.fstat(dfd)
                alive = (st.st_dev, st.st_ino) == dev_ino and _unix_fd_is_app_socket(dfd)
            except OSError:
                alive = False
            if not alive:
                del _detached_unix_listeners[dfd]
                try:
                    _real_os_close(lfd)
                except OSError:
                    pass
                if owns and _app_listener_owner[1] is token:
                    _app_listener_owner[0] = None
                    _app_listener_owner[1] = None

    def _close_detached_unix_fd(fd, close_fn):
        release = None
        if _detached_unix_listeners:
            with _app_bind_lock:
                entry = _detached_unix_listeners.get(fd)
                if entry is not None:
                    lfd, _bound_addr, owns, token, dev_ino = entry
                    del _detached_unix_listeners[fd]
                    matched = False
                    try:
                        st = os.fstat(fd)
                        matched = (st.st_dev, st.st_ino) == dev_ino and _unix_fd_is_app_socket(fd)
                    except OSError:
                        matched = True
                    release = (matched, lfd, owns, token)
        if release is not None and not release[0]:
            _matched, s_lfd, s_owns, s_token = release
            release = None
            try:
                _real_os_close(s_lfd)
            except OSError:
                pass
            _release_listener_owner(s_owns, s_token)
        try:
            return close_fn(fd)
        finally:
            if release is not None:
                _matched, lfd, owns, token = release
                try:
                    _real_os_close(lfd)
                except OSError:
                    pass
                _release_listener_owner(owns, token)

    def _doppel_os_close(fd):
        return _close_detached_unix_fd(fd, _real_os_close)

    def _doppel_socket_close(fd):
        if _WinNamedPipeServer is None:
            return _close_detached_unix_fd(fd, _real_socket_close)
        win_release = None
        if _detached_win_listeners:
            with _app_bind_lock:
                entry = _detached_win_listeners.get(fd)
                if entry is not None:
                    srv, _bound_addr, owns, token = entry
                    del _detached_win_listeners[fd]
                    srv._detached_info = None
                    win_release = (srv._matches_wake_fd(fd), srv, owns, token)
        if win_release is not None and not win_release[0]:
            _matched, s_srv, s_owns, s_token = win_release
            win_release = None
            try:
                s_srv.close()
            except Exception:
                pass
            _release_listener_owner(s_owns, s_token)
        try:
            return _real_socket_close(fd)
        finally:
            if win_release is not None:
                _matched, srv, owns, token = win_release
                try:
                    srv.close()
                except Exception:
                    pass
                _release_listener_owner(owns, token)

    # ---------------------------------------------- Windows named pipe bridge
    if os.name == "nt":
        import collections
        import ctypes
        import ctypes.wintypes as _wt
        import threading

        _k32 = ctypes.WinDLL("kernel32", use_last_error=True)
        _ULONG_PTR = ctypes.c_size_t

        class _OVERLAPPED(ctypes.Structure):
            _fields_ = [
                ("Internal", _ULONG_PTR),
                ("InternalHigh", _ULONG_PTR),
                ("Offset", _wt.DWORD),
                ("OffsetHigh", _wt.DWORD),
                ("hEvent", _wt.HANDLE),
            ]

        _k32.CreateNamedPipeW.argtypes = [_wt.LPCWSTR, _wt.DWORD, _wt.DWORD, _wt.DWORD, _wt.DWORD, _wt.DWORD, _wt.DWORD, ctypes.c_void_p]
        _k32.CreateNamedPipeW.restype = _wt.HANDLE
        _k32.ConnectNamedPipe.argtypes = [_wt.HANDLE, ctypes.POINTER(_OVERLAPPED)]
        _k32.ConnectNamedPipe.restype = _wt.BOOL
        _k32.CreateFileW.argtypes = [_wt.LPCWSTR, _wt.DWORD, _wt.DWORD, ctypes.c_void_p, _wt.DWORD, _wt.DWORD, _wt.HANDLE]
        _k32.CreateFileW.restype = _wt.HANDLE
        _k32.WaitNamedPipeW.argtypes = [_wt.LPCWSTR, _wt.DWORD]
        _k32.WaitNamedPipeW.restype = _wt.BOOL
        _k32.ReadFile.argtypes = [_wt.HANDLE, ctypes.c_void_p, _wt.DWORD, ctypes.POINTER(_wt.DWORD), ctypes.POINTER(_OVERLAPPED)]
        _k32.ReadFile.restype = _wt.BOOL
        _k32.WriteFile.argtypes = [_wt.HANDLE, ctypes.c_void_p, _wt.DWORD, ctypes.POINTER(_wt.DWORD), ctypes.POINTER(_OVERLAPPED)]
        _k32.WriteFile.restype = _wt.BOOL
        _k32.GetOverlappedResult.argtypes = [_wt.HANDLE, ctypes.POINTER(_OVERLAPPED), ctypes.POINTER(_wt.DWORD), _wt.BOOL]
        _k32.GetOverlappedResult.restype = _wt.BOOL
        _k32.CreateEventW.argtypes = [ctypes.c_void_p, _wt.BOOL, _wt.BOOL, _wt.LPCWSTR]
        _k32.CreateEventW.restype = _wt.HANDLE
        _k32.SetEvent.argtypes = [_wt.HANDLE]
        _k32.SetEvent.restype = _wt.BOOL
        _k32.ResetEvent.argtypes = [_wt.HANDLE]
        _k32.ResetEvent.restype = _wt.BOOL
        _k32.WaitForMultipleObjects.argtypes = [_wt.DWORD, ctypes.POINTER(_wt.HANDLE), _wt.BOOL, _wt.DWORD]
        _k32.WaitForMultipleObjects.restype = _wt.DWORD
        _k32.CancelIoEx.argtypes = [_wt.HANDLE, ctypes.c_void_p]
        _k32.CancelIoEx.restype = _wt.BOOL
        _k32.CloseHandle.argtypes = [_wt.HANDLE]
        _k32.CloseHandle.restype = _wt.BOOL

        _INVALID_HANDLE = ctypes.c_void_p(-1).value
        _PIPE_ACCESS_DUPLEX = 0x00000003
        _FILE_FLAG_OVERLAPPED = 0x40000000
        _FILE_FLAG_FIRST_PIPE_INSTANCE = 0x00080000
        _PIPE_TYPE_BYTE = 0x00000000
        _PIPE_READMODE_BYTE = 0x00000000
        _PIPE_WAIT = 0x00000000
        _PIPE_REJECT_REMOTE_CLIENTS = 0x00000008
        _PIPE_UNLIMITED_INSTANCES = 255
        _GENERIC_RW = 0xC0000000
        _OPEN_EXISTING = 3
        _ERROR_ACCESS_DENIED = 5
        _ERROR_PIPE_BUSY = 231
        _ERROR_PIPE_CONNECTED = 535
        _ERROR_IO_PENDING = 997
        _INFINITE = 0xFFFFFFFF

        def _start_pipe_pumps(pipe_handle, bridge_sock, cancel_on_sock_eof=True):
            ref_lock = threading.RLock()
            refs = [2]
            handle_closed = [False]
            cancelled = [False]
            cancel_on_eof = [cancel_on_sock_eof]
            sock_eof_seen = [False]

            def _cancel():
                with ref_lock:
                    cancelled[0] = True
                    if not handle_closed[0]:
                        _k32.CancelIoEx(pipe_handle, None)

            def _on_detach():
                do_cancel = False
                with ref_lock:
                    cancel_on_eof[0] = True
                    do_cancel = sock_eof_seen[0]
                if do_cancel:
                    _cancel()

            def _drop_ref():
                do_close = False
                with ref_lock:
                    refs[0] -= 1
                    if refs[0] == 0:
                        handle_closed[0] = True
                        do_close = True
                if do_close:
                    _k32.CloseHandle(pipe_handle)
                    try:
                        bridge_sock.close()
                    except OSError:
                        pass

            def _pipe_to_sock():
                ev = _k32.CreateEventW(None, True, False, None)
                buf = ctypes.create_string_buffer(65536)
                buf_len = len(buf)
                nread = _wt.DWORD()
                byref_nread = ctypes.byref(nread)
                try:
                    while True:
                        _k32.ResetEvent(ev)
                        ov = _OVERLAPPED(hEvent=ev)
                        byref_ov = ctypes.byref(ov)
                        with ref_lock:
                            if cancelled[0]:
                                break
                            ok = _k32.ReadFile(pipe_handle, buf, buf_len, byref_nread, byref_ov)
                        if not ok:
                            err = ctypes.get_last_error()
                            if err == _ERROR_IO_PENDING:
                                if not _k32.GetOverlappedResult(pipe_handle, byref_ov, byref_nread, True):
                                    break
                            else:
                                break
                        if nread.value == 0:
                            break
                        try:
                            bridge_sock.sendall(buf.raw[: nread.value])
                        except OSError:
                            break
                finally:
                    try:
                        bridge_sock.shutdown(_socket_mod.SHUT_WR)
                    except OSError:
                        pass
                    _k32.CloseHandle(ev)
                    _drop_ref()

            def _sock_to_pipe():
                ev = _k32.CreateEventW(None, True, False, None)
                nwritten = _wt.DWORD()
                byref_nwritten = ctypes.byref(nwritten)
                try:
                    while True:
                        try:
                            data = bridge_sock.recv(65536)
                        except OSError:
                            break
                        if not data:
                            break
                        offset = 0
                        total = len(data)
                        failed = False
                        while offset < total:
                            chunk = data[offset:]
                            chunk_len = len(chunk)
                            wbuf = ctypes.create_string_buffer(chunk, chunk_len)
                            _k32.ResetEvent(ev)
                            ov = _OVERLAPPED(hEvent=ev)
                            byref_ov = ctypes.byref(ov)
                            with ref_lock:
                                if cancelled[0]:
                                    failed = True
                                    break
                                ok = _k32.WriteFile(pipe_handle, wbuf, chunk_len, byref_nwritten, byref_ov)
                            if not ok:
                                err = ctypes.get_last_error()
                                if err == _ERROR_IO_PENDING:
                                    if not _k32.GetOverlappedResult(pipe_handle, byref_ov, byref_nwritten, True):
                                        failed = True
                                        break
                                else:
                                    failed = True
                                    break
                            if nwritten.value == 0:
                                failed = True
                                break
                            offset += nwritten.value
                        if failed:
                            break
                finally:
                    with ref_lock:
                        sock_eof_seen[0] = True
                        do_cancel = cancel_on_eof[0]
                    if do_cancel:
                        _cancel()
                    _k32.CloseHandle(ev)
                    _drop_ref()

            t1 = threading.Thread(target=_pipe_to_sock, daemon=True)
            t2 = threading.Thread(target=_sock_to_pipe, daemon=True)
            try:
                t1.start()
            except Exception:
                _drop_ref()
                _drop_ref()
                raise
            try:
                t2.start()
            except Exception:
                _cancel()
                _drop_ref()
                raise
            return _on_detach

        class _WinNamedPipeServer:
            def __init__(self, path):
                self._path = path
                self._lock = threading.RLock()
                self._queue = collections.deque()
                self._closed = False
                self._started = False
                self._accept_done = False
                self._stop_ev_closed = False
                self._accept_thread = None
                self._timeout = _socket_mod.getdefaulttimeout()
                self._watching = False
                self._detached_info = None
                self._stop_ev = _k32.CreateEventW(None, True, False, None)
                self._first_pipe = None
                self._lock_pipe = None
                try:
                    self._lock_pipe = self._create_pipe(first=True, path=path + ".lock")
                except Exception:
                    _k32.CloseHandle(self._stop_ev)
                    raise
                try:
                    self._wake_r, self._wake_w = _raw_socketpair()
                    self._wake_r.settimeout(self._timeout)
                except Exception:
                    _k32.CloseHandle(self._lock_pipe)
                    self._lock_pipe = None
                    _k32.CloseHandle(self._stop_ev)
                    raise

            def _close_stop_ev_unlocked(self):
                if not self._stop_ev_closed and self._closed and (not self._started or self._accept_done):
                    self._stop_ev_closed = True
                    _k32.CloseHandle(self._stop_ev)

            def _create_pipe(self, first=False, path=None):
                target = self._path if path is None else path
                max_inst = 1 if path is not None else _PIPE_UNLIMITED_INSTANCES
                open_mode = _PIPE_ACCESS_DUPLEX | _FILE_FLAG_OVERLAPPED
                if first:
                    open_mode |= _FILE_FLAG_FIRST_PIPE_INSTANCE
                h = _k32.CreateNamedPipeW(
                    target,
                    open_mode,
                    _PIPE_TYPE_BYTE | _PIPE_READMODE_BYTE | _PIPE_WAIT | _PIPE_REJECT_REMOTE_CLIENTS,
                    max_inst,
                    65536,
                    65536,
                    0,
                    None,
                )
                if h in (None, 0, _INVALID_HANDLE):
                    err = ctypes.get_last_error()
                    if first and err in (_ERROR_ACCESS_DENIED, _ERROR_PIPE_BUSY):
                        raise OSError(errno.EADDRINUSE, f"Address already in use: {self._path}")
                    raise OSError(errno.EACCES, f"CreateNamedPipeW failed: {err}")
                return h

            def listen(self):
                with self._lock:
                    if self._started or self._closed:
                        return
                    self._first_pipe = self._create_pipe(first=True)
                    t = threading.Thread(target=self._accept_loop, daemon=True)
                    try:
                        t.start()
                    except Exception:
                        _k32.CloseHandle(self._first_pipe)
                        self._first_pipe = None
                        raise
                    self._started = True
                    self._accept_thread = t

            def _accept_loop(self):
                conn_ev = _k32.CreateEventW(None, True, False, None)
                handles = (_wt.HANDLE * 2)(conn_ev, self._stop_ev)
                with self._lock:
                    if self._closed:
                        pipe = None
                    else:
                        pipe = self._first_pipe
                        self._first_pipe = None
                try:
                    while True:
                        with self._lock:
                            if self._closed:
                                break
                        if pipe is None:
                            try:
                                pipe = self._create_pipe(first=False)
                            except OSError:
                                break
                        _k32.ResetEvent(conn_ev)
                        ov = _OVERLAPPED(hEvent=conn_ev)
                        ok = _k32.ConnectNamedPipe(pipe, ctypes.byref(ov))
                        if not ok:
                            err = ctypes.get_last_error()
                            if err == _ERROR_IO_PENDING:
                                res = _k32.WaitForMultipleObjects(2, handles, False, _INFINITE)
                                if res != 0:
                                    _k32.CancelIoEx(pipe, ctypes.byref(ov))
                                    dummy = _wt.DWORD()
                                    _k32.GetOverlappedResult(pipe, ctypes.byref(ov), ctypes.byref(dummy), True)
                                    _k32.CloseHandle(pipe)
                                    pipe = None
                                    break
                                dummy = _wt.DWORD()
                                if not _k32.GetOverlappedResult(pipe, ctypes.byref(ov), ctypes.byref(dummy), False):
                                    _k32.CloseHandle(pipe)
                                    pipe = None
                                    continue
                            elif err != _ERROR_PIPE_CONNECTED:
                                _k32.CloseHandle(pipe)
                                pipe = None
                                with self._lock:
                                    if self._closed:
                                        break
                                continue
                        connected = pipe
                        pipe = None
                        try:
                            pipe = self._create_pipe(first=False)
                        except OSError:
                            pipe = None
                        try:
                            app_sock, bridge_sock = _raw_socketpair()
                        except Exception:
                            _k32.CloseHandle(connected)
                            continue
                        try:
                            detach_fn = _start_pipe_pumps(connected, bridge_sock, cancel_on_sock_eof=False)
                        except Exception:
                            try:
                                app_sock.close()
                            except OSError:
                                pass
                            continue
                        with self._lock:
                            if self._closed:
                                try:
                                    app_sock.close()
                                except OSError:
                                    pass
                                try:
                                    detach_fn()
                                except Exception:
                                    pass
                                break
                            self._queue.append((app_sock, detach_fn))
                            try:
                                self._wake_w.sendall(b"\x01")
                            except OSError:
                                q_sock, q_detach = self._queue.pop()
                                try:
                                    q_sock.close()
                                except OSError:
                                    pass
                                try:
                                    q_detach()
                                except Exception:
                                    pass
                                break
                finally:
                    if pipe is not None:
                        _k32.CloseHandle(pipe)
                    _k32.CloseHandle(conn_ev)
                    with self._lock:
                        self._accept_done = True
                        self._close_stop_ev_unlocked()

            def fileno(self):
                return self._wake_r.fileno()

            def _matches_wake_fd(self, fd):
                with self._lock:
                    if self._closed:
                        return False
                    try:
                        cand = _RealSocket(_socket_mod.AF_INET, _socket_mod.SOCK_STREAM, fileno=fd)
                    except OSError:
                        return False
                    try:
                        return cand.getpeername() == self._wake_w.getsockname()
                    except OSError:
                        return False
                    finally:
                        try:
                            cand.detach()
                        except OSError:
                            pass

            def detach(self, bound_addr, owns, token):
                start_watch = False
                with _app_bind_lock:
                    with self._lock:
                        if self._closed:
                            raise OSError(errno.EBADF, "Bad file descriptor")
                        fd = self._wake_r.detach()
                        self._detached_info = (fd, owns, token)
                        _detached_win_listeners[fd] = (self, bound_addr, owns, token)
                        if not self._watching:
                            self._watching = True
                            start_watch = True
                if start_watch:
                    def _watch():
                        try:
                            while True:
                                try:
                                    data = self._wake_w.recv(1)
                                except (TimeoutError, getattr(_socket_mod, "timeout", TimeoutError), InterruptedError):
                                    continue
                                except OSError:
                                    break
                                if not data:
                                    break
                        finally:
                            info = None
                            with _app_bind_lock:
                                self._watching = False
                                cur = self._detached_info
                                if cur is not None and _detached_win_listeners.get(cur[0], (None,))[0] is self:
                                    info = cur
                                    self._detached_info = None
                                    del _detached_win_listeners[cur[0]]
                            if info is not None:
                                _dfd, d_owns, d_token = info
                                self.close()
                                _release_listener_owner(d_owns, d_token)

                    threading.Thread(target=_watch, daemon=True).start()
                return fd

            def reattach(self, fd):
                with self._lock:
                    if self._closed:
                        return False
                    try:
                        cand = _RealSocket(_socket_mod.AF_INET, _socket_mod.SOCK_STREAM, fileno=fd)
                    except OSError:
                        return False
                    try:
                        if cand.getpeername() != self._wake_w.getsockname():
                            cand.detach()
                            return False
                    except OSError:
                        try:
                            cand.detach()
                        except OSError:
                            pass
                        return False
                    self._wake_r = cand
                    cand.settimeout(self._timeout)
                    return True

            def settimeout(self, value):
                self._timeout = value
                self._wake_r.settimeout(value)

            def gettimeout(self):
                return self._wake_r.gettimeout()

            def setblocking(self, flag):
                self._wake_r.setblocking(flag)
                self._timeout = self._wake_r.gettimeout()

            def accept(self):
                with self._lock:
                    if self._closed:
                        raise OSError(errno.EBADF, "Bad file descriptor")
                    if not self._started:
                        raise OSError(errno.EINVAL, "Invalid argument")
                b = self._wake_r.recv(1)
                if not b:
                    raise OSError(errno.EBADF, "Bad file descriptor")
                with self._lock:
                    if self._closed or not self._queue:
                        raise OSError(errno.EBADF, "Bad file descriptor")
                    sock, detach_fn = self._queue.popleft()
                sock.settimeout(_socket_mod.getdefaulttimeout())
                return sock, detach_fn

            def close(self):
                with self._lock:
                    if self._closed:
                        return
                    self._closed = True
                    _k32.SetEvent(self._stop_ev)
                    if self._first_pipe is not None:
                        _k32.CloseHandle(self._first_pipe)
                        self._first_pipe = None
                    try:
                        self._wake_w.close()
                    except OSError:
                        pass
                    while self._queue:
                        q_sock, q_detach = self._queue.popleft()
                        try:
                            q_sock.close()
                        except OSError:
                            pass
                        try:
                            q_detach()
                        except Exception:
                            pass
                    started = self._started
                    t = self._accept_thread
                try:
                    self._wake_r.close()
                except OSError:
                    pass
                if started and t is not None and threading.current_thread() is not t:
                    t.join(timeout=5.0)
                with self._lock:
                    if self._lock_pipe is not None:
                        _k32.CloseHandle(self._lock_pipe)
                        self._lock_pipe = None
                    self._close_stop_ev_unlocked()

        def _win_dial_pipe_socket(path):
            while True:
                h = _k32.CreateFileW(path, _GENERIC_RW, 0, None, _OPEN_EXISTING, _FILE_FLAG_OVERLAPPED, None)
                if h not in (None, 0, _INVALID_HANDLE):
                    break
                err = ctypes.get_last_error()
                if err == _ERROR_PIPE_BUSY:
                    if _k32.WaitNamedPipeW(path, 5000):
                        continue
                raise ConnectionRefusedError(errno.ECONNREFUSED, f"cannot connect to pipe {path}: winerr {err}")
            try:
                client_sock, bridge_sock = _raw_socketpair()
            except Exception:
                _k32.CloseHandle(h)
                raise
            client_sock.settimeout(_socket_mod.getdefaulttimeout())
            try:
                detach_fn = _start_pipe_pumps(h, bridge_sock, cancel_on_sock_eof=False)
            except Exception:
                try:
                    client_sock.close()
                except OSError:
                    pass
                raise
            return client_sock, detach_fn
    else:
        _WinNamedPipeServer = None
        _win_dial_pipe_socket = None

    def _rewrite_connect_addr(family, address):
        if family not in (_socket_mod.AF_INET, _socket_mod.AF_INET6) or not isinstance(address, tuple) or len(address) < 2:
            return address, None
        host, port = address[0], int(address[1])
        synth = _lookup_synth(host)
        if synth is not None:
            kind, orig_host, orig_port = synth
            if kind == "app":
                return None, "app"
            return None, _report_blocked(orig_host, orig_port)
        routed = _route_for(host, port)
        if routed is not None:
            return routed, None
        if _is_app_self_target(host, port):
            return None, "app"
        if _in_container and _app_socket and _app_port is not None and _app_host and port == 80 and _bare_host(host) == _app_host:
            return ("127.0.0.1", _app_port), None
        if _outbound_proxy:
            if _app_host and _bare_host(host) == _app_host:
                return None, _report_blocked(host, port)
            if not _is_local_or_noproxy(host):
                return None, _report_blocked(host, port)
        return address, None

    def _patch_socket(mod):
        nonlocal _socket_mod, _RealSocket, _DoppelSocket, _real_getaddrinfo, _real_socket_close
        _socket_mod = mod
        _RealSocket = mod.socket
        _real_getaddrinfo = mod.getaddrinfo
        _real_socket_close = getattr(mod, "close", None)

        _real_getfqdn = getattr(mod, "getfqdn", None)
        if _real_getfqdn is not None:
            def _doppel_getfqdn(name=""):
                raw = str(name or "").strip()
                if raw == "" or _is_loopback_host(raw):
                    return "localhost"
                return _real_getfqdn(name)

            mod.getfqdn = _doppel_getfqdn

        if not (_outbound_proxy or _app_socket):
            return

        class _DoppelSocket(_RealSocket):
            def __init__(self, family=-1, type=-1, proto=-1, fileno=None):
                if fileno is not None and _WinNamedPipeServer is not None and _detached_win_listeners:
                    adopt_win = None
                    stale_win = None
                    with _app_bind_lock:
                        entry = _detached_win_listeners.get(fileno)
                        if entry is not None:
                            srv, bound_addr, owns, token = entry
                            del _detached_win_listeners[fileno]
                            srv._detached_info = None
                            if srv.reattach(fileno):
                                adopt_win = (srv, bound_addr, owns, token)
                            else:
                                stale_win = (srv, owns, token)
                    if stale_win is not None:
                        s_srv, s_owns, s_token = stale_win
                        try:
                            s_srv.close()
                        except Exception:
                            pass
                        _release_listener_owner(s_owns, s_token)
                    if adopt_win is not None:
                        srv, bound_addr, owns, token = adopt_win
                        with _app_bind_lock:
                            orig_family = _app_listener_owner[0] if _app_listener_owner[1] is token else _socket_mod.AF_INET
                        f_arg = orig_family if family == -1 else family
                        t_arg = _socket_mod.SOCK_STREAM if type == -1 else type
                        p_arg = 0 if proto == -1 else proto
                        try:
                            super().__init__(f_arg, t_arg, p_arg)
                        except Exception:
                            try:
                                srv.detach(bound_addr, owns, token)
                            except OSError:
                                pass
                            raise
                        self._doppel_listener = None
                        self._doppel_unix_lock_fd = None
                        self._doppel_owns_listener = owns
                        self._doppel_listener_token = token
                        self._doppel_pipe_server = srv
                        self._doppel_delegate = None
                        self._doppel_detach_hook = None
                        self._doppel_addr = bound_addr
                        self._doppel_is_unix_conn = False
                        self._doppel_pending_timeout = None
                        self._doppel_has_pending_timeout = False
                        self._doppel_listener_state = None
                        self._doppel_finalizer = None
                        self._doppel_delegate_state = None
                        self._doppel_delegate_finalizer = None
                        self._arm_listener_finalizer()
                        return
                if fileno is not None and _WinNamedPipeServer is None and _detached_unix_listeners:
                    adopt_unix = None
                    stale_unix = None
                    with _app_bind_lock:
                        entry = _detached_unix_listeners.get(fileno)
                        if entry is not None:
                            lfd, bound_addr, owns, token, dev_ino = entry
                            matched = False
                            try:
                                st = os.fstat(fileno)
                                matched = (st.st_dev, st.st_ino) == dev_ino and _unix_fd_is_app_socket(fileno)
                            except OSError:
                                matched = False
                            del _detached_unix_listeners[fileno]
                            if matched:
                                adopt_unix = (entry, lfd, bound_addr, owns, token)
                            else:
                                stale_unix = (lfd, owns, token)
                    if stale_unix is not None:
                        s_lfd, s_owns, s_token = stale_unix
                        try:
                            _real_os_close(s_lfd)
                        except OSError:
                            pass
                        _release_listener_owner(s_owns, s_token)
                    if adopt_unix is not None:
                        entry, lfd, bound_addr, owns, token = adopt_unix
                        with _app_bind_lock:
                            orig_family = _app_listener_owner[0] if _app_listener_owner[1] is token else _socket_mod.AF_INET
                        f_arg = orig_family if family == -1 else family
                        t_arg = _socket_mod.SOCK_STREAM if type == -1 else type
                        p_arg = 0 if proto == -1 else proto
                        inited = False
                        try:
                            super().__init__(f_arg, t_arg, p_arg)
                            inited = True
                            u = _RealSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM, fileno=fileno)
                        except Exception:
                            if inited:
                                try:
                                    super().close()
                                except OSError:
                                    pass
                            with _app_bind_lock:
                                _detached_unix_listeners[fileno] = entry
                            raise
                        self._doppel_listener = u
                        self._doppel_unix_lock_fd = lfd
                        self._doppel_owns_listener = owns
                        self._doppel_listener_token = token
                        self._doppel_pipe_server = None
                        self._doppel_delegate = None
                        self._doppel_detach_hook = None
                        self._doppel_addr = bound_addr
                        self._doppel_is_unix_conn = False
                        self._doppel_pending_timeout = None
                        self._doppel_has_pending_timeout = False
                        self._doppel_listener_state = None
                        self._doppel_finalizer = None
                        self._doppel_delegate_state = None
                        self._doppel_delegate_finalizer = None
                        self._arm_listener_finalizer()
                        return
                super().__init__(family, type, proto, fileno)
                self._doppel_listener = None
                self._doppel_unix_lock_fd = None
                self._doppel_owns_listener = False
                self._doppel_listener_token = None
                self._doppel_pipe_server = None
                self._doppel_delegate = None
                self._doppel_detach_hook = None
                self._doppel_addr = None
                self._doppel_is_unix_conn = False
                self._doppel_pending_timeout = None
                self._doppel_has_pending_timeout = False
                self._doppel_listener_state = None
                self._doppel_finalizer = None
                self._doppel_delegate_state = None
                self._doppel_delegate_finalizer = None

            def _arm_listener_finalizer(self):
                self._disarm_listener_finalizer()
                state = [
                    self._doppel_pipe_server,
                    self._doppel_listener,
                    self._doppel_unix_lock_fd,
                    self._doppel_owns_listener,
                    self._doppel_listener_token,
                ]
                import weakref

                fin = weakref.finalize(self, _cleanup_listener_state, state)
                fin.atexit = False
                self._doppel_listener_state = state
                self._doppel_finalizer = fin

            def _disarm_listener_finalizer(self):
                state, self._doppel_listener_state = self._doppel_listener_state, None
                fin, self._doppel_finalizer = self._doppel_finalizer, None
                if state is not None:
                    state[:] = [None, None, None, False, None]
                if fin is not None:
                    fin.detach()

            def _arm_delegate_finalizer(self):
                self._disarm_delegate_finalizer()
                if self._doppel_delegate is not None and self._doppel_detach_hook is not None:
                    import weakref

                    state = [self._doppel_delegate, self._doppel_detach_hook]
                    fin = weakref.finalize(self, _cleanup_delegate_state, state)
                    fin.atexit = False
                    self._doppel_delegate_state = state
                    self._doppel_delegate_finalizer = fin

            def _disarm_delegate_finalizer(self):
                state, self._doppel_delegate_state = self._doppel_delegate_state, None
                fin, self._doppel_delegate_finalizer = self._doppel_delegate_finalizer, None
                if state is not None:
                    state[:] = [None, None]
                if fin is not None:
                    fin.detach()

            def _apply_pending_timeout(self, target):
                if self._doppel_has_pending_timeout:
                    target.settimeout(self._doppel_pending_timeout)

            def fileno(self):
                if self._doppel_pipe_server is not None:
                    return self._doppel_pipe_server.fileno()
                if self._doppel_listener is not None:
                    return self._doppel_listener.fileno()
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.fileno()
                return super().fileno()

            def detach(self):
                if self._doppel_pipe_server is not None:
                    self._disarm_listener_finalizer()
                    srv, self._doppel_pipe_server = self._doppel_pipe_server, None
                    owns = self._doppel_owns_listener
                    self._doppel_owns_listener = False
                    token, self._doppel_listener_token = self._doppel_listener_token, None
                    bound_addr, self._doppel_addr = self._doppel_addr, None
                    try:
                        super().close()
                    except OSError:
                        pass
                    return srv.detach(bound_addr, owns, token)
                if self._doppel_delegate is not None:
                    self._disarm_delegate_finalizer()
                    d, self._doppel_delegate = self._doppel_delegate, None
                    detach_hook, self._doppel_detach_hook = self._doppel_detach_hook, None
                    if detach_hook is not None:
                        detach_hook()
                    try:
                        super().close()
                    except OSError:
                        pass
                    return d.detach()
                if self._doppel_listener is not None:
                    self._disarm_listener_finalizer()
                    u, self._doppel_listener = self._doppel_listener, None
                    lfd, self._doppel_unix_lock_fd = self._doppel_unix_lock_fd, None
                    owns = self._doppel_owns_listener
                    self._doppel_owns_listener = False
                    token, self._doppel_listener_token = self._doppel_listener_token, None
                    bound_addr, self._doppel_addr = self._doppel_addr, None
                    fd = u.detach()
                    dev_ino = None
                    try:
                        st = os.fstat(fd)
                        dev_ino = (st.st_dev, st.st_ino)
                    except OSError:
                        dev_ino = None
                    if lfd is not None and dev_ino is not None:
                        with _app_bind_lock:
                            _detached_unix_listeners[fd] = (lfd, bound_addr, owns, token, dev_ino)
                    else:
                        if lfd is not None:
                            try:
                                _real_os_close(lfd)
                            except OSError:
                                pass
                        _release_listener_owner(owns, token)
                    try:
                        super().close()
                    except OSError:
                        pass
                    return fd
                return super().detach()

            def settimeout(self, value):
                self._doppel_pending_timeout = value
                self._doppel_has_pending_timeout = True
                if self._doppel_pipe_server is not None:
                    self._doppel_pipe_server.settimeout(value)
                    return
                if self._doppel_listener is not None:
                    self._doppel_listener.settimeout(value)
                    return
                if self._doppel_delegate is not None:
                    self._doppel_delegate.settimeout(value)
                    return
                super().settimeout(value)

            def gettimeout(self):
                if self._doppel_pipe_server is not None:
                    return self._doppel_pipe_server.gettimeout()
                if self._doppel_listener is not None:
                    return self._doppel_listener.gettimeout()
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.gettimeout()
                return super().gettimeout()

            def setblocking(self, flag):
                self._doppel_pending_timeout = None if flag else 0.0
                self._doppel_has_pending_timeout = True
                if self._doppel_pipe_server is not None:
                    self._doppel_pipe_server.setblocking(flag)
                    return
                if self._doppel_listener is not None:
                    self._doppel_listener.setblocking(flag)
                    return
                if self._doppel_delegate is not None:
                    self._doppel_delegate.setblocking(flag)
                    return
                super().setblocking(flag)

            def setsockopt(self, level, optname, value, *args):
                if level == _socket_mod.IPPROTO_TCP and (
                    self._doppel_pipe_server is not None
                    or self._doppel_listener is not None
                    or self._doppel_is_unix_conn
                    or self._doppel_delegate is not None
                ):
                    return None
                if self._doppel_pipe_server is not None:
                    return None
                if self._doppel_listener is not None:
                    try:
                        return self._doppel_listener.setsockopt(level, optname, value, *args)
                    except OSError:
                        return None
                if self._doppel_delegate is not None:
                    try:
                        return self._doppel_delegate.setsockopt(level, optname, value, *args)
                    except OSError:
                        return None
                if self._doppel_is_unix_conn:
                    try:
                        return super().setsockopt(level, optname, value, *args)
                    except OSError:
                        return None
                return super().setsockopt(level, optname, value, *args)

            def getsockopt(self, level, optname, *args):
                if self._doppel_delegate is not None:
                    try:
                        return self._doppel_delegate.getsockopt(level, optname, *args)
                    except OSError:
                        if level == _socket_mod.IPPROTO_TCP:
                            return super().getsockopt(level, optname, *args)
                        raise
                if self._doppel_listener is not None:
                    try:
                        return self._doppel_listener.getsockopt(level, optname, *args)
                    except OSError:
                        if level == _socket_mod.IPPROTO_TCP:
                            return super().getsockopt(level, optname, *args)
                        raise
                if self._doppel_is_unix_conn:
                    try:
                        return super().getsockopt(level, optname, *args)
                    except OSError:
                        if level == _socket_mod.IPPROTO_TCP:
                            if args:
                                if args[0] < 0 or args[0] > 1024:
                                    raise OSError(errno.EINVAL, "getsockopt buflen out of range")
                                if args[0] > 0:
                                    return bytes(args[0])
                            return 0
                        raise
                return super().getsockopt(level, optname, *args)

            def getsockname(self):
                if self._doppel_addr is not None:
                    return self._doppel_addr
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.getsockname()
                return super().getsockname()

            def getpeername(self):
                if self._doppel_is_unix_conn:
                    return ("127.0.0.1", 0)
                if self._doppel_delegate is not None:
                    return ("127.0.0.1", 0)
                return super().getpeername()

            def bind(self, address):
                sock_type = self.type & ~getattr(_socket_mod, "SOCK_NONBLOCK", 0) & ~getattr(_socket_mod, "SOCK_CLOEXEC", 0)
                if (
                    _app_socket
                    and not _in_container
                    and _app_port is not None
                    and self.family in (_socket_mod.AF_INET, _socket_mod.AF_INET6)
                    and sock_type == _socket_mod.SOCK_STREAM
                    and isinstance(address, tuple)
                    and len(address) >= 2
                    and address[1] == _app_port
                    and _is_loopback_host(address[0])
                ):
                    host = address[0] or ("127.0.0.1" if self.family == _socket_mod.AF_INET else "::1")
                    bound_addr = (host, _app_port) if self.family == _socket_mod.AF_INET else (host, _app_port, 0, 0)
                    with _app_bind_lock:
                        if _WinNamedPipeServer is None:
                            _reap_detached_unix_listeners_unlocked()
                        if _app_listener_owner[0] is not None:
                            if _app_listener_owner[0] != self.family:
                                raise OSError(errno.EADDRNOTAVAIL, "Address already bound on another address family")
                            raise OSError(errno.EADDRINUSE, "Address already in use")
                        if _WinNamedPipeServer is not None:
                            srv = _WinNamedPipeServer(_app_socket)
                            self._apply_pending_timeout(srv)
                            self._doppel_pipe_server = srv
                        else:
                            import fcntl as _fcntl_mod
                            lock_fd = os.open(_app_socket + ".lock", os.O_CREAT | os.O_RDWR | getattr(os, "O_CLOEXEC", 0), 0o600)
                            try:
                                try:
                                    _fcntl_mod.flock(lock_fd, _fcntl_mod.LOCK_EX | _fcntl_mod.LOCK_NB)
                                except OSError as exc:
                                    if exc.errno in (errno.EAGAIN, errno.EWOULDBLOCK, errno.EACCES):
                                        raise OSError(errno.EADDRINUSE, "Address already in use")
                                    raise
                                probe = _RealSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM)
                                try:
                                    probe.settimeout(0.2)
                                    probe.connect(_app_socket)
                                except FileNotFoundError:
                                    pass
                                except ConnectionRefusedError:
                                    try:
                                        os.unlink(_app_socket)
                                    except OSError:
                                        pass
                                except (OSError, BlockingIOError):
                                    raise OSError(errno.EADDRINUSE, "Address already in use")
                                else:
                                    raise OSError(errno.EADDRINUSE, "Address already in use")
                                finally:
                                    probe.close()
                                u = _RealSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM)
                                try:
                                    u.bind(_app_socket)
                                except Exception:
                                    u.close()
                                    raise
                                self._apply_pending_timeout(u)
                                self._doppel_listener = u
                                self._doppel_unix_lock_fd = lock_fd
                            except Exception:
                                try:
                                    _real_os_close(lock_fd)
                                except OSError:
                                    pass
                                raise
                        token = object()
                        self._doppel_addr = bound_addr
                        self._doppel_owns_listener = True
                        self._doppel_listener_token = token
                        _app_listener_owner[0] = self.family
                        _app_listener_owner[1] = token
                        self._arm_listener_finalizer()
                    return None
                return super().bind(address)

            def listen(self, backlog=128):
                if self._doppel_pipe_server is not None:
                    self._doppel_pipe_server.listen()
                    return None
                if self._doppel_listener is not None:
                    return self._doppel_listener.listen(backlog)
                return super().listen(backlog)

            def accept(self):
                if self._doppel_pipe_server is not None:
                    sock, detach_hook = self._doppel_pipe_server.accept()
                    try:
                        conn = _DoppelSocket(self.family, _socket_mod.SOCK_STREAM)
                    except Exception:
                        try:
                            sock.close()
                        except OSError:
                            pass
                        try:
                            detach_hook()
                        except Exception:
                            pass
                        raise
                    conn._doppel_delegate = sock
                    conn._doppel_detach_hook = detach_hook
                    conn._doppel_addr = self._doppel_addr
                    conn._arm_delegate_finalizer()
                    return conn, ("127.0.0.1", 0)
                if self._doppel_listener is not None:
                    raw, _ = self._doppel_listener.accept()
                    conn = _DoppelSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM, fileno=raw.detach())
                    conn._doppel_is_unix_conn = True
                    conn._doppel_addr = self._doppel_addr
                    return conn, ("127.0.0.1", 0)
                return super().accept()

            def _connect_app_socket(self):
                if _win_dial_pipe_socket is not None:
                    sock, detach_hook = _win_dial_pipe_socket(_app_socket)
                    self._apply_pending_timeout(sock)
                    self._doppel_delegate = sock
                    self._doppel_detach_hook = detach_hook
                    self._arm_delegate_finalizer()
                else:
                    u = _RealSocket(_socket_mod.AF_UNIX, _socket_mod.SOCK_STREAM)
                    self._apply_pending_timeout(u)
                    self._doppel_delegate = u
                    try:
                        u.connect(_app_socket)
                    except BlockingIOError:
                        raise
                    except Exception:
                        self._doppel_delegate = None
                        u.close()
                        raise

            def _rewrite_connect(self, address):
                return _rewrite_connect_addr(self.family, address)

            def connect(self, address):
                rewritten, action = self._rewrite_connect(address)
                if action == "app":
                    self._connect_app_socket()
                    return None
                if isinstance(action, Exception):
                    raise action
                return super().connect(rewritten)

            def connect_ex(self, address):
                try:
                    self.connect(address)
                    return 0
                except OSError as exc:
                    return exc.errno or errno.ECONNREFUSED

            def send(self, data, flags=0):
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.send(data, flags)
                return super().send(data, flags)

            def sendall(self, data, flags=0):
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.sendall(data, flags)
                return super().sendall(data, flags)

            def recv(self, bufsize, flags=0):
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.recv(bufsize, flags)
                return super().recv(bufsize, flags)

            def recv_into(self, buffer, nbytes=0, flags=0):
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.recv_into(buffer, nbytes, flags)
                return super().recv_into(buffer, nbytes, flags)

            def shutdown(self, how):
                if self._doppel_delegate is not None:
                    return self._doppel_delegate.shutdown(how)
                return super().shutdown(how)

            def _real_close(self):
                self._disarm_listener_finalizer()
                self._disarm_delegate_finalizer()
                detach_hook, self._doppel_detach_hook = self._doppel_detach_hook, None
                if self._doppel_pipe_server is not None:
                    srv, self._doppel_pipe_server = self._doppel_pipe_server, None
                    owns = self._doppel_owns_listener
                    self._doppel_owns_listener = False
                    token, self._doppel_listener_token = self._doppel_listener_token, None
                    try:
                        srv.close()
                    finally:
                        _release_listener_owner(owns, token)
                if self._doppel_listener is not None:
                    u, self._doppel_listener = self._doppel_listener, None
                    lfd, self._doppel_unix_lock_fd = self._doppel_unix_lock_fd, None
                    owns = self._doppel_owns_listener
                    self._doppel_owns_listener = False
                    token, self._doppel_listener_token = self._doppel_listener_token, None
                    try:
                        u.close()
                    finally:
                        if lfd is not None:
                            try:
                                _real_os_close(lfd)
                            except OSError:
                                pass
                        _release_listener_owner(owns, token)
                if self._doppel_delegate is not None:
                    d, self._doppel_delegate = self._doppel_delegate, None
                    try:
                        d.close()
                    finally:
                        if detach_hook is not None:
                            try:
                                detach_hook()
                            except Exception:
                                pass
                super()._real_close()

        mod.socket = _DoppelSocket
        mod.getaddrinfo = _doppel_getaddrinfo
        if _app_socket and not _in_container:
            if _WinNamedPipeServer is not None:
                def _patch_proactor(_windows_events):
                    IocpProactor = _windows_events.IocpProactor
                    _real_accept = IocpProactor.accept

                    async def _accept_pipe(proactor, listener):
                        # The listener fd is the connected wake socket, so AcceptEx
                        # cannot accept on it. Leave the byte queued for accept().
                        await proactor.recv(listener, 1, _socket_mod.MSG_PEEK)
                        conn, addr = listener.accept()
                        conn.settimeout(listener.gettimeout())
                        return conn, addr

                    def _proactor_accept(proactor, listener):
                        if getattr(listener, "_doppel_pipe_server", None) is not None:
                            return proactor._loop.create_task(_accept_pipe(proactor, listener))
                        return _real_accept(proactor, listener)

                    IocpProactor.accept = _proactor_accept

                _preload("asyncio.windows_events")
                _on_import("asyncio.windows_events", _patch_proactor)
            if _real_socket_close is not None:
                mod.close = _doppel_socket_close

    def _doppel_getaddrinfo(host, port, family=0, type=0, proto=0, flags=0):
        port_num = None
        if isinstance(port, int):
            port_num = port
        elif isinstance(port, str):
            if port.isdigit():
                port_num = int(port)
            elif port.lower() == "http":
                port_num = 80
            elif port.lower() == "https":
                port_num = 443
        if port_num is not None:
            if (
                _app_socket
                and not _in_container
                and _app_port is not None
                and port_num == _app_port
                and family == 0
                and (type == _socket_mod.SOCK_STREAM or (flags & _socket_mod.AI_PASSIVE))
                and type in (0, _socket_mod.SOCK_STREAM)
                and proto in (0, _socket_mod.IPPROTO_TCP)
            ):
                if os.name == "nt":
                    stype = type
                    sproto = proto
                else:
                    stype = type or _socket_mod.SOCK_STREAM
                    sproto = proto or _socket_mod.IPPROTO_TCP
                if (flags & _socket_mod.AI_PASSIVE) and not (flags & _socket_mod.AI_CANONNAME) and host in (None, ""):
                    return [(_socket_mod.AF_INET, stype, sproto, "", ("0.0.0.0", _app_port))]
                if host not in (None, "") and not (flags & (_socket_mod.AI_NUMERICHOST | _socket_mod.AI_CANONNAME)):
                    b_local = _bare_host(host)
                    if b_local == "localhost" or b_local.endswith(".localhost"):
                        return [(_socket_mod.AF_INET, stype, sproto, "", ("127.0.0.1", _app_port))]
            if not (flags & _socket_mod.AI_PASSIVE) and host not in (None, ""):
                stype = type or _socket_mod.SOCK_STREAM
                sproto = proto or _socket_mod.IPPROTO_TCP
                routed = _route_for(host, port_num)
                b = _bare_host(host)
                handled = routed is not None or (_app_host and b == _app_host) or (_outbound_proxy and not _is_local_or_noproxy(host))
                if handled and family == _socket_mod.AF_INET6:
                    raise _socket_mod.gaierror(_socket_mod.EAI_NONAME, "Name or service not known")
                if routed is not None:
                    return [(_socket_mod.AF_INET, stype, sproto, "", routed)]
                if _app_host and b == _app_host:
                    if _app_socket and port_num == 80:
                        if _in_container and _app_port is not None:
                            return [(_socket_mod.AF_INET, stype, sproto, "", ("127.0.0.1", _app_port))]
                        ip = _alloc_synth_ip("app", host, 80)
                        return [(_socket_mod.AF_INET, stype, sproto, "", (ip, 80))]
                    if _outbound_proxy:
                        ip = _alloc_synth_ip("block", host, port_num)
                        return [(_socket_mod.AF_INET, stype, sproto, "", (ip, port_num))]
                elif _outbound_proxy and not _is_local_or_noproxy(host):
                    ip = _alloc_synth_ip("block", host, port_num)
                    return [(_socket_mod.AF_INET, stype, sproto, "", (ip, port_num))]
        return _real_getaddrinfo(host, port, family, type, proto, flags)

    def _patch_ssl(mod):
        nonlocal _ssl_mod, _real_wrap_socket, _real_load_default_certs, _real_set_default_verify_paths
        nonlocal _real_wrap_bio, _real_ssl_connect, _real_ssl_connect_ex
        _ssl_mod = mod
        _real_wrap_socket = mod.SSLContext.wrap_socket
        _real_load_default_certs = mod.SSLContext.load_default_certs
        _real_set_default_verify_paths = mod.SSLContext.set_default_verify_paths
        _real_wrap_bio = getattr(mod.SSLContext, "wrap_bio", None)
        _real_ssl_connect = mod.SSLSocket.connect
        _real_ssl_connect_ex = mod.SSLSocket.connect_ex

        def _doppel_load_default_certs(self, purpose=mod.Purpose.SERVER_AUTH):
            _real_load_default_certs(self, purpose)
            if purpose == mod.Purpose.SERVER_AUTH:
                _ensure_doppel_ca(self)

        mod.SSLContext.load_default_certs = _doppel_load_default_certs
        mod.SSLContext.set_default_verify_paths = _doppel_set_default_verify_paths
        mod.SSLContext.wrap_socket = _doppel_wrap_socket
        if _real_wrap_bio is not None:
            mod.SSLContext.wrap_bio = _doppel_wrap_bio
        mod.SSLSocket.connect = _doppel_ssl_connect
        mod.SSLSocket.connect_ex = _doppel_ssl_connect_ex

    def _exec_ssl(exec_module, mod):
        # ssl binds socket.socket while it is imported and derives SSLSocket
        # from it. That must be the original class, as it was when the shim
        # loaded ssl before replacing socket.socket: SSLSocket has its own
        # connect patches. Only the import statement in ssl's own namespace
        # sees the original. Every other module and thread keeps the patched
        # socket module throughout.
        import socket as _sm

        real_socket = _RealSocket
        if real_socket is None or _sm.socket is real_socket:
            return exec_module(mod)

        import builtins

        class _SocketNames:
            socket = real_socket

            def __getattr__(self, attr):
                return getattr(_sm, attr)

        names = _SocketNames()
        ssl_globals = mod.__dict__
        outer_import = builtins.__import__

        def _import(name, globals=None, locals=None, fromlist=(), level=0):
            found = outer_import(name, globals, locals, fromlist, level)
            if found is _sm and globals is ssl_globals and fromlist and "socket" in fromlist:
                return names
            return found

        builtins.__import__ = _import
        try:
            exec_module(mod)
        finally:
            if builtins.__import__ is _import:
                builtins.__import__ = outer_import

    _preload("socket", "ssl")
    _on_import("socket", _patch_socket)
    if _outbound_proxy or _app_socket:
        _on_import("ssl", _patch_ssl, _exec_ssl)
        if _app_socket and not _in_container and _WinNamedPipeServer is None:
            os.close = _doppel_os_close

    if hasattr(os, "register_at_fork"):
        _fork_count = 0
        _fork_lock = _allocate_lock()
        _all_fork_locks = (_fork_lock, _clock_lock, _site_cache_lock, _process_sites_lock, _synth_lock, _app_bind_lock, _ssl_ca_lock)
        if _initial_process_key is not None:
            _all_fork_locks = _all_fork_locks + (_child_counts_lock, _child_refs_lock, _stream_state_lock)

        def _fork_before():
            for lk in _all_fork_locks:
                lk.acquire()

        def _fork_parent():
            nonlocal _fork_count
            if _initial_process_key is not None:
                _fork_count += 1
            for lk in reversed(_all_fork_locks):
                lk.release()

        def _fork_child():
            nonlocal _fork_count, _current_process_key, _current_hashseed
            nonlocal _process_stream, _real_pid, _real_ppid, _fixed_pid, _fixed_ppid
            for lk in _all_fork_locks:
                reinit = getattr(lk, "_at_fork_reinit", None)
                if reinit is not None:
                    reinit()
                else:
                    while True:
                        try:
                            lk.release()
                        except RuntimeError:
                            break
            if _initial_process_key is None:
                return
            _fork_count += 1
            n = _fork_count
            _fork_count = 0

            parent_fixed = _fixed_pid
            _real_pid = _real_getpid()
            _real_ppid = _real_getppid()
            _fixed_ppid = parent_fixed
            sys._doppel_real_pid = _real_pid

            _current_process_key = f"{_current_process_key}/fork.{n}"
            _current_hashseed = str(_fnv1a_32(_current_process_key.encode("utf-8")))
            os.environ["DOPPEL_SEED"] = _current_process_key
            _fixed_pid = _fixed_pid_for(_current_process_key)
            _process_stream = _Stream(_current_process_key)
            _process_sites.clear()
            _child_counts.clear()
            _child_refs.clear()
            _stream_state_hashes.clear()
            if _request_var is not None:
                _request_var.set(None)

        os.register_at_fork(
            before=_fork_before,
            after_in_parent=_fork_parent,
            after_in_child=_fork_child,
        )

    _chain_other_sitecustomize(here)


_install()
