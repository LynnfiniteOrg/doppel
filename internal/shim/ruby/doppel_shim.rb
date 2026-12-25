# frozen_string_literal: true

# doppel's Ruby runtime shim. The loader doppel_shim.rb, which RUBYLIB and
# RUBYOPT="-rdoppel_shim" load, evaluates this file.
# Fixes wall-clock APIs (leaving monotonic clocks untouched) and seeds
# Random, Kernel#rand, Array#sample/shuffle, SecureRandom, and OpenSSL::Random
# across macOS (including SIP-protected /usr/bin/ruby), Linux, and Windows.

return if defined?(::DoppelShim::INSTALLED)

module DoppelShim
  def self.shareable(obj)
    if defined?(::Ractor) && ::Ractor.respond_to?(:make_shareable)
      ::Ractor.make_shareable(obj)
    else
      obj.freeze
    end
  end

  INSTALLED = true
  UNDEFINED = shareable(Object.new)
  SHIM_FILE = shareable(File.expand_path(__FILE__))
  LOADER_FILE = shareable(File.join(File.dirname(SHIM_FILE), "doppel_shim.rb"))
  HAS_RACTOR = defined?(::Ractor) && ::Ractor.respond_to?(:current) && ::Ractor.respond_to?(:main)
  HAS_RACTOR_CLASS_STORE = HAS_RACTOR && ::Ractor.respond_to?(:[]) && ::Ractor.respond_to?(:[]=)
  HAS_RACTOR_INST_STORE = HAS_RACTOR && !HAS_RACTOR_CLASS_STORE &&
                          ::Ractor.method_defined?(:[]) && ::Ractor.method_defined?(:[]=)

  RFC3339_RE = /\A(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:[Zz]|([+-])(\d{2}):(\d{2}))\z/

  def self.days_from_civil(y, m, d)
    y -= 1 if m <= 2
    era = (y >= 0 ? y : y - 399) / 400
    yoe = y - era * 400
    doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1
    doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
    era * 146_097 + doe - 719_468
  end

  def self.parse_rfc3339_ns(s)
    return nil if s.nil? || s.empty?

    m = RFC3339_RE.match(s)
    return nil unless m

    y = m[1].to_i
    mo = m[2].to_i
    d = m[3].to_i
    h = m[4].to_i
    mi = m[5].to_i
    sec = m[6].to_i
    return nil if mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || sec > 60

    frac = m[7] || ""
    nsec = (frac + "000000000")[0, 9].to_i
    offset = 0
    if m[8]
      oh = m[9].to_i
      om = m[10].to_i
      return nil if oh > 23 || om > 59

      sign = m[8] == "+" ? -1 : 1
      offset = sign * (oh * 3600 + om * 60)
    end
    total_sec = days_from_civil(y, mo, d) * 86_400 + h * 3600 + mi * 60 + sec + offset
    total_sec * 1_000_000_000 + nsec
  end

  INITIAL_CLOCK_NS = parse_rfc3339_ns(ENV["DOPPEL_CLOCK"])
  CLOCK_FILE_PATH = begin
    cf = ENV["DOPPEL_CLOCK_FILE"]
    cf && !cf.empty? ? shareable(cf.dup) : nil
  end
  INITIAL_SEED = begin
    s = ENV["DOPPEL_SEED"]
    s ? shareable(s.dup) : nil
  end

  # Windows uses named pipes for both endpoints.
  APP_PORT = ENV["DOPPEL_PORT"].to_s.freeze
  APP_SOCKET = ENV["DOPPEL_APP_SOCKET"].to_s.freeze
  CONTROL = ENV["DOPPEL_CONTROL"].to_s.freeze
  REDIRECT = !APP_SOCKET.empty? && APP_PORT.match?(/\A[1-9]\d*\z/)
  APP_RUNTIME = RUBY_PLATFORM !~ /mswin|mingw|cygwin/ && (REDIRECT || !CONTROL.empty?)

  if INITIAL_CLOCK_NS || INITIAL_SEED || APP_RUNTIME
    require "digest/sha2"
    Digest::SHA256.digest("")
    require "monitor"
    require "rbconfig"

    def self.in_main_ractor?
      !HAS_RACTOR || ::Ractor.current.equal?(::Ractor.main)
    end

    def self.ractor_local_get(key)
      if HAS_RACTOR_CLASS_STORE
        ::Ractor[key]
      elsif HAS_RACTOR_INST_STORE
        ::Ractor.current[key]
      else
        Thread.current[key]
      end
    end

    def self.ractor_local_set(key, val)
      if HAS_RACTOR_CLASS_STORE
        ::Ractor[key] = val
      elsif HAS_RACTOR_INST_STORE
        ::Ractor.current[key] = val
      else
        Thread.current[key] = val
      end
    end

    def self.sync_trap_safe(lock)
      entered = false
      lock.synchronize do
        entered = true
        yield
      end
    rescue ThreadError => e
      raise if entered || !e.message.include?("trap context")

      yield
    end

    class ClockState
      def initialize(initial_ns, file_path)
        @ns = initial_ns
        @lock = Mutex.new
        @io = nil
        @has_pread = false
        if file_path
          begin
            @io = File.open(file_path, "rb")
            @has_pread = @io.respond_to?(:pread)
          rescue SystemCallError
            @io = nil
          end
        end
      end

      def now_ns
        io = @io
        return @ns unless io

        if @has_pread
          ns = read_pread(io)
          cur = @ns
          return cur unless ns && ns > cur

          begin
            @lock.synchronize do
              @ns = ns if ns > @ns
              @ns
            end
          rescue ThreadError => e
            raise unless e.message.include?("trap context")

            ns
          end
        else
          begin
            @lock.synchronize do
              read_locked if @io
              @ns
            end
          rescue ThreadError => e
            raise unless e.message.include?("trap context")

            @ns
          end
        end
      end

      private

      def read_pread(io)
        8.times do
          a = io.pread(8, 0)
          b = io.pread(8, 0)
          return nil if a.nil? || b.nil? || a.bytesize != 8 || b.bytesize != 8

          return a.unpack1("q<") if a == b
        end
        nil
      rescue SystemCallError, IOError
        @io = nil
        nil
      end

      def read_locked
        return unless @io

        8.times do
          @io.seek(0)
          a = @io.read(8)
          @io.seek(0)
          b = @io.read(8)
          return if a.nil? || b.nil? || a.bytesize != 8 || b.bytesize != 8

          if a == b
            ns = a.unpack1("q<")
            @ns = ns if ns > @ns
            return
          end
        end
      rescue SystemCallError, IOError
        @io = nil
      end
    end

    @main_clock_state = INITIAL_CLOCK_NS ? ClockState.new(INITIAL_CLOCK_NS, CLOCK_FILE_PATH) : nil

    def self.clock_state
      return @main_clock_state if in_main_ractor?

      st = ractor_local_get(:_doppel_clock_state)
      return st if st

      st = ClockState.new(INITIAL_CLOCK_NS, CLOCK_FILE_PATH)
      ractor_local_set(:_doppel_clock_state, st)
      st
    end

    def self.now_ns
      return INITIAL_CLOCK_NS unless CLOCK_FILE_PATH

      clock_state.now_ns
    end

    TIME_AT_SUPPORTS_IN = begin
      Time.at(0, 0, :nanosecond, in: "+00:00")
      true
    rescue ArgumentError, TypeError
      false
    end

    def self.fixed_time(klass = Time, in_tz = UNDEFINED)
      ns = now_ns
      sec, nsec = ns.divmod(1_000_000_000)
      if in_tz.equal?(UNDEFINED)
        klass.at(sec, nsec, :nanosecond)
      elsif TIME_AT_SUPPORTS_IN
        klass.at(sec, nsec, :nanosecond, in: in_tz)
      else
        klass.at(sec, nsec, :nanosecond)
      end
    end

    REALTIME_CLOCKS = begin
      clocks = [
        :CLOCK_REALTIME,
        :GETTIMEOFDAY_BASED_CLOCK_REALTIME,
        :TIME_BASED_CLOCK_REALTIME
      ]
      clocks << Process::CLOCK_REALTIME if defined?(Process::CLOCK_REALTIME)
      clocks << Process::CLOCK_REALTIME_COARSE if defined?(Process::CLOCK_REALTIME_COARSE)
      clocks << Process::CLOCK_REALTIME_FAST if defined?(Process::CLOCK_REALTIME_FAST)
      clocks << Process::CLOCK_REALTIME_PRECISE if defined?(Process::CLOCK_REALTIME_PRECISE)
      shareable(clocks)
    end

    def self.clock_gettime_value(unit)
      ns = now_ns
      case unit
      when :float_second then ns / 1_000_000_000.0
      when :float_millisecond then ns / 1_000_000.0
      when :float_microsecond then ns / 1_000.0
      when :float_nanosecond then ns.to_f
      when :second then ns / 1_000_000_000
      when :millisecond then ns / 1_000_000
      when :microsecond then ns / 1_000
      when :nanosecond then ns
      else UNDEFINED
      end
    end

    class Stream
      def initialize(key)
        @prefix = ("doppel ruby shim\x00" + key + "\x00").b.freeze
        @counter = 0
        @buf = "".b
        @pos = 0
        @lock = Monitor.new
        @prng = nil
        @prng_seed = nil
      end

      def read(n)
        return "".b if n <= 0

        DoppelShim.sync_trap_safe(@lock) { read_unlocked(n) }
      end

      def with_prng
        DoppelShim.sync_trap_safe(@lock) do
          ensure_prng_unlocked
          yield @prng
        end
      end

      def reseed_prng
        DoppelShim.sync_trap_safe(@lock) do
          prev = @prng_seed || initial_prng_seed_unlocked
          next_seed = bytes_to_int(read_unlocked(16))
          rng = Random.new(next_seed)
          @prng_seed = rng.seed
          @prng = rng
          prev
        end
      end

      def current_seed
        DoppelShim.sync_trap_safe(@lock) do
          ensure_prng_unlocked
          @prng_seed
        end
      end

      private

      def read_unlocked(n)
        out = "".b
        while out.bytesize < n
          avail = @buf.bytesize - @pos
          if avail <= 0
            next_buf = Digest::SHA256.digest(@prefix + [@counter].pack("Q<"))
            @counter += 1
            @pos = 0
            @buf = next_buf
            avail = @buf.bytesize
          end
          take = n - out.bytesize
          take = avail if avail < take
          slice = @buf.byteslice(@pos, take)
          @pos += slice.bytesize
          out << slice
        end
        out
      end

      def initial_prng_seed_unlocked
        bytes_to_int(Digest::SHA256.digest(@prefix + "random\x00".b))
      end

      def ensure_prng_unlocked
        return if @prng

        rng = Random.new(initial_prng_seed_unlocked)
        @prng_seed = rng.seed
        @prng = rng
      end

      def bytes_to_int(bytes)
        bytes.unpack1("H*").to_i(16)
      end
    end

    class RandomState
      def initialize(process_key)
        @lock = Monitor.new
        @process_key = process_key.dup.freeze
        @process_stream = Stream.new(@process_key)
        @process_sites = {}
        @site_cache = {}
        @explicit_rng = nil
        @explicit_seed = nil
        @fork_count = 0
        @child_counts = Hash.new(0)
      end

      def reset_after_fork(child_key)
        @lock = Monitor.new
        @process_key = child_key.dup.freeze
        @process_stream = Stream.new(@process_key)
        @process_sites = {}
        @explicit_rng = nil
        @explicit_seed = nil
        @fork_count = 0
        @child_counts = Hash.new(0)
      end

      def site_cache_get(p)
        DoppelShim.sync_trap_safe(@lock) { @site_cache[p] }
      end

      def site_cache_set(p, val)
        DoppelShim.sync_trap_safe(@lock) { @site_cache[p] = val }
      end

      def stream_for(site, req_key)
        if req_key && STREAMS_SETTING != "process"
          key = site.empty? ? "#{@process_key}/request/#{req_key}" : "#{@process_key}/request/#{req_key}##{site}"
          return DoppelShim.sync_trap_safe(@lock) { @process_sites[key] ||= Stream.new(key) }
        end
        return @process_stream if site.empty?

        DoppelShim.sync_trap_safe(@lock) { @process_sites[site] ||= Stream.new("#{@process_key}##{site}") }
      end

      def explicit_seed
        DoppelShim.sync_trap_safe(@lock) { @explicit_seed }
      end

      def with_explicit_rng
        rng = DoppelShim.sync_trap_safe(@lock) { @explicit_rng }
        return [false, nil] unless rng

        [true, DoppelShim.sync_trap_safe(@lock) { yield rng }]
      end

      def clear_explicit_seed
        DoppelShim.sync_trap_safe(@lock) do
          old = @explicit_seed
          @explicit_rng = nil
          @explicit_seed = nil
          old
        end
      end

      def set_explicit_rng(new_rng)
        DoppelShim.sync_trap_safe(@lock) do
          old = @explicit_seed
          @explicit_rng = new_rng
          @explicit_seed = new_rng.seed
          old
        end
      end

      def next_fork_key
        DoppelShim.sync_trap_safe(@lock) do
          @fork_count += 1
          "#{@process_key}/fork.#{@fork_count}"
        end
      end

      def next_child_seed(prog)
        DoppelShim.sync_trap_safe(@lock) do
          @child_counts[prog] += 1
          "#{@process_key}/#{prog}.#{@child_counts[prog]}"
        end
      end
    end

    if INITIAL_SEED
      PROCESS_SEED = INITIAL_SEED
      STREAMS_SETTING = begin
        st = ENV["DOPPEL_STREAMS"]
        shareable(st.nil? || st.empty? ? "file" : st.dup)
      end
      BY_SITE = (STREAMS_SETTING == "file")
      START_CWD = shareable(begin
        Dir.pwd
      rescue SystemCallError
        ""
      end)
      STDLIB_DIRS = shareable(%w[rubylibdir archdir].map do |k|
        d = RbConfig::CONFIG[k]
        d && !d.empty? ? File.expand_path(d) : nil
      end.compact.uniq)
      RANDOM_DEFAULT_INSTANCE = if !::Random.respond_to?(:seed) && defined?(::Random::DEFAULT) && ::Random::DEFAULT.is_a?(::Random)
                                  ::Random::DEFAULT
                                end

      @main_random_state = RandomState.new(PROCESS_SEED)
    else
      RANDOM_DEFAULT_INSTANCE = nil
    end

    def self.ractor_seed_key
      rname = ::Ractor.current.respond_to?(:name) ? ::Ractor.current.name : nil
      if rname && !rname.empty?
        "#{PROCESS_SEED}/ractor/#{rname}"
      else
        "#{PROCESS_SEED}/ractor"
      end
    end

    def self.random_state
      return @main_random_state if in_main_ractor?

      st = ractor_local_get(:_doppel_random_state)
      return st if st

      st = RandomState.new(ractor_seed_key)
      ractor_local_set(:_doppel_random_state, st)
      st
    end

    def self.stdlib_file?(path)
      return true if path.start_with?("<internal:")

      norm = File.expand_path(path)
      return true if norm == SHIM_FILE || norm == LOADER_FILE
      return false if norm.include?("/gems/") || norm.include?("/site_ruby/") || norm.include?("/vendor_ruby/")

      STDLIB_DIRS.any? { |dir| norm == dir || norm.start_with?(dir + "/") }
    rescue StandardError
      false
    end

    def self.site_of(path)
      return path.tr("\\", "/") unless path.start_with?("/") || path.match?(/\A[A-Za-z]:[\/\\]/)

      norm = File.expand_path(path).tr("\\", "/")
      cwd = START_CWD.tr("\\", "/")
      if !cwd.empty?
        prefix = cwd.end_with?("/") ? cwd : cwd + "/"
        return norm[prefix.length, norm.length - prefix.length] if norm.start_with?(prefix)
      end
      norm
    rescue StandardError
      path.tr("\\", "/")
    end

    def self.caller_site(st)
      locs = caller_locations(2)
      return "" unless locs

      locs.each do |loc|
        p = loc.absolute_path || loc.path
        next if p.nil? || p.empty?
        next if p == SHIM_FILE || p == LOADER_FILE || p.start_with?("<internal:")

        cached = st.site_cache_get(p)
        unless cached.nil?
          return cached unless cached.empty?

          next
        end

        val = stdlib_file?(p) ? "" : site_of(p)
        st.site_cache_set(p, val)
        return val unless val.empty?
      end
      ""
    end

    def self.current_stream(st = random_state)
      site = BY_SITE ? caller_site(st) : ""
      req_key = Thread.current[:_doppel_request]
      st.stream_for(site, req_key)
    end

    def self.coerce_int(n)
      return n if n.is_a?(Integer)
      raise TypeError, "no implicit conversion of #{n.class} into Integer" unless n.respond_to?(:to_int)

      val = n.to_int
      unless val.is_a?(Integer)
        raise TypeError, "can't convert #{n.class} to Integer (#{n.class}#to_int gives #{val.class})"
      end

      val
    end

    def self.check_byte_count(n)
      count = coerce_int(n)
      raise ArgumentError, "negative string size (or size too big)" if count < 0

      count
    end

    def self.urandom(n)
      count = check_byte_count(n)
      return "".b if count == 0

      current_stream.read(count)
    end

    def self.new_seed
      current_stream.read(16).unpack1("H*").to_i(16)
    end

    def self.current_default_seed
      st = random_state
      explicit = st.explicit_seed
      return explicit unless explicit.nil?

      current_stream(st).current_seed
    end

    def self.default_rng_arg?(rng)
      rng.equal?(::Random) || (RANDOM_DEFAULT_INSTANCE && rng.equal?(RANDOM_DEFAULT_INSTANCE))
    end

    def self.use_default_rng?(kwargs)
      !kwargs.key?(:random) || default_rng_arg?(kwargs[:random])
    end

    def self.with_default_prng(&block)
      st = random_state
      used, result = st.with_explicit_rng(&block)
      return result if used

      current_stream(st).with_prng(&block)
    end

    def self.prepare_random_args(args, allow_nil: false)
      return args if args.empty?
      if args.length > 1
        raise ArgumentError, "wrong number of arguments (given #{args.length}, expected 0..1)"
      end

      arg = args[0]
      return args if arg.is_a?(Integer) || arg.is_a?(Float) || arg.is_a?(Range)
      return args if allow_nil && arg.nil?
      return [coerce_int(arg)] if arg.respond_to?(:to_int)

      raise ArgumentError, "invalid argument - #{arg.inspect}"
    end

    def self.random_rand(args)
      prepared = prepare_random_args(args)
      with_default_prng { |rng| rng.rand(*prepared) }
    end

    def self.random_number(args)
      prepared = prepare_random_args(args, allow_nil: true)
      with_default_prng do |rng|
        if rng.respond_to?(:random_number)
          rng.random_number(*prepared)
        elsif prepared.empty? || prepared[0].nil? || prepared[0] == 0
          rng.rand
        else
          rng.rand(*prepared)
        end
      end
    end

    def self.kernel_rand(max = UNDEFINED)
      if max.equal?(UNDEFINED) || max.nil?
        with_default_prng(&:rand)
      elsif max.is_a?(Range)
        with_default_prng { |rng| rng.rand(max) }
      elsif max.is_a?(Integer)
        n = max.abs
        with_default_prng { |rng| n == 0 ? rng.rand : rng.rand(n) }
      elsif max.is_a?(Float)
        n = max.to_i.abs
        with_default_prng { |rng| n == 0 ? rng.rand : rng.rand(n) }
      else
        n = coerce_int(max).abs
        with_default_prng { |rng| n == 0 ? rng.rand : rng.rand(n) }
      end
    end

    def self.srand_call(seed = UNDEFINED)
      st = random_state
      if seed.equal?(UNDEFINED)
        stream = current_stream(st)
        prev = st.clear_explicit_seed
        stream_prev = stream.reseed_prng
        return prev || stream_prev
      end

      seed_int = coerce_int(seed)
      new_rng = Random.new(seed_int)
      stream = current_stream(st)
      prev = st.set_explicit_rng(new_rng)
      prev || stream.current_seed
    end

    def self.next_fork_key
      random_state.next_fork_key
    end

    def self.after_fork(child_key)
      key = shareable(child_key.dup)
      remove_const(:PROCESS_SEED) if const_defined?(:PROCESS_SEED, false)
      const_set(:PROCESS_SEED, key)
      ENV["DOPPEL_SEED"] = child_key
      @main_random_state.reset_after_fork(key)
    end

    def self.coerce_str_if_possible(obj)
      return obj if obj.is_a?(String)
      return nil unless obj.respond_to?(:to_str)

      val = obj.to_str
      unless val.is_a?(String)
        raise TypeError, "can't convert #{obj.class} to String (#{obj.class}#to_str gives #{val.class})"
      end

      val
    end

    def self.normalize_popen_args(args)
      return [nil, args] if args.empty?

      first = args.first
      if first.is_a?(Hash)
        cmd = args[1]
        cmd_str = coerce_str_if_possible(cmd)
        return [nil, args] if cmd_str.nil?

        normalized = cmd_str.equal?(cmd) ? args : [first, cmd_str] + args.drop(2)
        if cmd_str == "-"
          explicit = first["DOPPEL_SEED"]
          target = (explicit.is_a?(String) && !explicit.empty?) ? explicit : :derive
          return [target, normalized]
        end
        return [nil, normalized]
      end

      first_str = coerce_str_if_possible(first)
      return [nil, args] if first_str.nil?

      normalized = first_str.equal?(first) ? args : [first_str] + args.drop(1)
      return [:derive, normalized] if first_str == "-"

      [nil, normalized]
    end

    def self.prog_name_for(cmd_arg)
      raw = cmd_arg
      raw = raw.first while raw.is_a?(Array)
      return "child" unless raw.is_a?(String) && !raw.empty?

      first = raw.strip.split(/\s+/, 2).first
      base = File.basename(first || "child")
      base.empty? ? "child" : base
    end

    def self.next_child_seed(prog)
      random_state.next_child_seed(prog)
    end

    def self.inject_child_seed(args, popen: false)
      return args if args.empty?

      first = args.first
      if first.is_a?(Hash)
        return args if first.key?("DOPPEL_SEED")

        cmd_arg = args[1]
        return args if cmd_arg.nil? || (popen && cmd_arg == "-")

        merged = first.dup
        merged["DOPPEL_SEED"] = next_child_seed(prog_name_for(cmd_arg))
        return [merged] + args.drop(1)
      end

      if popen && first.is_a?(Array) && first.first.is_a?(Hash)
        inner_env = first.first
        return args if inner_env.key?("DOPPEL_SEED")

        cmd_arg = first[1]
        return args if cmd_arg.nil?

        merged = inner_env.dup
        merged["DOPPEL_SEED"] = next_child_seed(prog_name_for(cmd_arg))
        return [[merged] + first.drop(1)] + args.drop(1)
      end

      return args if popen && first == "-"

      [{ "DOPPEL_SEED" => next_child_seed(prog_name_for(first)) }] + args
    end

    @date_patched = false
    @securerandom_patched = false
    @openssl_patched = false
    @random_number_patched = false
    @random_default_number_patched = false

    module TimePatch
      def now(*args, **kwargs)
        if args.empty?
          return DoppelShim.fixed_time(self) if kwargs.empty?
          return DoppelShim.fixed_time(self, kwargs[:in]) if kwargs.size == 1 && kwargs.key?(:in)
        end
        kwargs.empty? ? super(*args) : super(*args, **kwargs)
      end

      def new(*args, **kwargs)
        if args.empty?
          return DoppelShim.fixed_time(self) if kwargs.empty?
          return DoppelShim.fixed_time(self, kwargs[:in]) if kwargs.size == 1 && kwargs.key?(:in)
        end
        kwargs.empty? ? super(*args) : super(*args, **kwargs)
      end
    end

    module ProcessClockPatch
      def clock_gettime(clock_id, unit = :float_second)
        if REALTIME_CLOCKS.include?(clock_id)
          val = DoppelShim.clock_gettime_value(unit)
          return val unless val.equal?(UNDEFINED)
        end
        super
      end
    end

    module DatePatch
      def today(start = ::Date::ITALY)
        t = DoppelShim.fixed_time
        new(t.year, t.month, t.day, start)
      end
    end

    module DateTimePatch
      def now(start = ::Date::ITALY)
        dt = DoppelShim.fixed_time.to_datetime
        start == ::Date::ITALY ? dt : dt.new_start(start)
      end
    end

    module RandomClassPatch
      def urandom(n)
        DoppelShim.urandom(n)
      end

      def new_seed
        DoppelShim.new_seed
      end

      def rand(*args)
        DoppelShim.random_rand(args)
      end

      def bytes(n)
        count = DoppelShim.check_byte_count(n)
        DoppelShim.with_default_prng { |rng| rng.bytes(count) }
      end

      def srand(seed = UNDEFINED)
        DoppelShim.srand_call(seed)
      end
    end

    module RandomInitializePatch
      def initialize(*args)
        if args.empty?
          super(DoppelShim.new_seed)
        else
          super(*args)
        end
      end
    end

    module RandomSeedPatch
      def seed
        DoppelShim.current_default_seed
      end
    end

    module RandomNumberPatch
      def random_number(*args)
        DoppelShim.random_number(args)
      end
    end

    module RandomDefaultInstancePatch
      def rand(*args)
        DoppelShim.random_rand(args)
      end

      def bytes(n)
        count = DoppelShim.check_byte_count(n)
        DoppelShim.with_default_prng { |rng| rng.bytes(count) }
      end

      def seed
        DoppelShim.current_default_seed
      end
    end

    module KernelRandPublicPatch
      def rand(max = UNDEFINED)
        DoppelShim.kernel_rand(max)
      end

      def srand(seed = UNDEFINED)
        DoppelShim.srand_call(seed)
      end
    end

    module KernelRandPrivatePatch
      private

      def rand(max = UNDEFINED)
        DoppelShim.kernel_rand(max)
      end

      def srand(seed = UNDEFINED)
        DoppelShim.srand_call(seed)
      end
    end

    module ArrayRandomPatch
      def sample(*args, **kwargs)
        unless DoppelShim.use_default_rng?(kwargs)
          return args.empty? ? super(**kwargs) : super(*args, **kwargs)
        end

        if args.empty?
          DoppelShim.with_default_prng do |rng|
            super(**kwargs.merge(random: rng))
          end
        elsif args.length == 1
          count = DoppelShim.coerce_int(args[0])
          DoppelShim.with_default_prng do |rng|
            super(count, **kwargs.merge(random: rng))
          end
        else
          super(*args, **kwargs)
        end
      end

      def shuffle(**kwargs)
        return super(**kwargs) unless DoppelShim.use_default_rng?(kwargs)

        DoppelShim.with_default_prng do |rng|
          super(**kwargs.merge(random: rng))
        end
      end

      def shuffle!(**kwargs)
        return super(**kwargs) unless DoppelShim.use_default_rng?(kwargs)

        DoppelShim.with_default_prng do |rng|
          super(**kwargs.merge(random: rng))
        end
      end
    end

    module SecureRandomPatch
      def gen_random(n = nil)
        DoppelShim.urandom(n.nil? ? 16 : n)
      end

      def bytes(n)
        DoppelShim.urandom(n)
      end

      def random_bytes(n = nil)
        DoppelShim.urandom(n.nil? ? 16 : n)
      end
    end

    module OpenSSLRandomPatch
      def random_bytes(n)
        DoppelShim.urandom(n)
      end

      def pseudo_bytes(n)
        DoppelShim.urandom(n)
      end
    end

    module ProcessForkPatch
      def fork(&block)
        child_key = DoppelShim.next_fork_key
        if block
          super do
            DoppelShim.after_fork(child_key)
            block.call
          end
        else
          pid = super()
          DoppelShim.after_fork(child_key) if pid.nil?
          pid
        end
      end
    end

    module KernelForkPublicPatch
      def fork(&block)
        Process.fork(&block)
      end
    end

    module KernelForkPrivatePatch
      private

      def fork(&block)
        Process.fork(&block)
      end
    end

    module ProcessSpawnPatch
      def spawn(*args, **kwargs)
        patched = DoppelShim.inject_child_seed(args)
        kwargs.empty? ? super(*patched) : super(*patched, **kwargs)
      end
    end

    module KernelSpawnPublicPatch
      def spawn(*args, **kwargs)
        patched = DoppelShim.inject_child_seed(args)
        kwargs.empty? ? super(*patched) : super(*patched, **kwargs)
      end

      def system(*args, **kwargs)
        patched = DoppelShim.inject_child_seed(args)
        kwargs.empty? ? super(*patched) : super(*patched, **kwargs)
      end
    end

    module KernelSpawnPrivatePatch
      private

      def spawn(*args, **kwargs)
        patched = DoppelShim.inject_child_seed(args)
        kwargs.empty? ? super(*patched) : super(*patched, **kwargs)
      end

      def system(*args, **kwargs)
        patched = DoppelShim.inject_child_seed(args)
        kwargs.empty? ? super(*patched) : super(*patched, **kwargs)
      end
    end

    module IOPopenPatch
      def popen(*args, **kwargs, &block)
        fork_target, normalized = DoppelShim.normalize_popen_args(args)
        if fork_target
          child_key = fork_target == :derive ? DoppelShim.next_fork_key : fork_target
          if block
            if kwargs.empty?
              return super(*normalized) do |io|
                DoppelShim.after_fork(child_key) if io.nil?
                yield io
              end
            else
              return super(*normalized, **kwargs) do |io|
                DoppelShim.after_fork(child_key) if io.nil?
                yield io
              end
            end
          else
            io = kwargs.empty? ? super(*normalized) : super(*normalized, **kwargs)
            DoppelShim.after_fork(child_key) if io.nil?
            return io
          end
        end

        patched = DoppelShim.inject_child_seed(normalized, popen: true)
        kwargs.empty? ? super(*patched, &block) : super(*patched, **kwargs, &block)
      end
    end

    # Net::HTTP and most HTTP gems find doppel's outbound proxy in the
    # environment, and pass it by for the hosts in NO_PROXY. A value from the
    # app (its start command, or a .env file it loads) is replaced by doppel's,
    # which child processes then inherit too.
    if !ENV["DOPPEL_OUTBOUND_PROXY"].to_s.empty?
      # Without ::1, which URI::Generic.use_proxy? reads as "1", so that every
      # host ending in .1 would pass the proxy by. Ruby goes directly to names
      # and addresses of this computer anyway, and doppel's proxy lets others
      # reach them.
      NO_PROXY = "localhost,127.0.0.1"

      def self.pin_no_proxy
        %w[NO_PROXY no_proxy].each do |key|
          ENV[key] = NO_PROXY if ENV[key] != NO_PROXY
        end
      end

      # The value to store for key: doppel's in place of one of the app's. One
      # that ENV refuses is left alone, so that the app gets Ruby's own error.
      def self.own_no_proxy(key, value)
        return value unless key.is_a?(String) && key.casecmp("no_proxy") == 0 && value.is_a?(String)
        return value if !value.encoding.ascii_compatible? || value.include?("\0")

        NO_PROXY
      end

      def self.own_no_proxy_in(vars)
        hash = Hash.try_convert(vars)
        return vars if hash.nil? || hash.all? { |key, value| own_no_proxy(key, value).equal?(value) }

        hash = hash.dup
        hash.each { |key, value| hash[key] = own_no_proxy(key, value) }
      end

      module EnvPatch
        def []=(key, value)
          super(key, DoppelShim.own_no_proxy(key, value))
          value
        ensure
          DoppelShim.pin_no_proxy
        end

        def store(key, value)
          super(key, DoppelShim.own_no_proxy(key, value))
          value
        ensure
          DoppelShim.pin_no_proxy
        end

        def update(*vars)
          DoppelShim.pin_no_proxy
          if block_given?
            # Both names are set, so the block decides about them. It gets the
            # app's values, and only its result is replaced.
            super(*vars) { |key, old, new| DoppelShim.own_no_proxy(key, yield(key, old, new)) }
          else
            super(*vars.map { |v| DoppelShim.own_no_proxy_in(v) })
          end
        ensure
          DoppelShim.pin_no_proxy
        end

        # Ruby 2.6 has no ENV.merge!.
        if ENV.respond_to?(:merge!)
          def merge!(*vars)
            DoppelShim.pin_no_proxy
            if block_given?
              super(*vars) { |key, old, new| DoppelShim.own_no_proxy(key, yield(key, old, new)) }
            else
              super(*vars.map { |v| DoppelShim.own_no_proxy_in(v) })
            end
          ensure
            DoppelShim.pin_no_proxy
          end
        end

        def replace(vars)
          super(DoppelShim.own_no_proxy_in(vars))
        ensure
          DoppelShim.pin_no_proxy
        end
      end

      pin_no_proxy
      ENV.singleton_class.prepend(EnvPatch)
    end

    if APP_RUNTIME
      require "socket"

      def self.app_port?(port)
        REDIRECT && port.to_s == APP_PORT
      end

      def self.self_connection?(host, port)
        app_port?(port) && %w[localhost 127.0.0.1 ::1 [::1]].include?(host.to_s.downcase)
      end

      # WEBrick and Puma expect IP address tuples on the accepted socket.
      module LocalSocket
        # Net::HTTP and Puma enable TCP_NODELAY unconditionally.
        def setsockopt(*args)
          return 0 if args[0] == Socket::IPPROTO_TCP && args[1] == Socket::TCP_NODELAY

          super
        end

        def addr(*)
          ["AF_INET", is_a?(LocalClient) ? 0 : APP_PORT.to_i, "localhost", "127.0.0.1"]
        end

        def peeraddr(*)
          ["AF_INET", is_a?(LocalClient) ? APP_PORT.to_i : 0, "localhost", "127.0.0.1"]
        end
      end

      module LocalClient
        include LocalSocket
      end

      module LocalServer
        include LocalSocket

        def accept
          super.extend(LocalSocket)
        end

        def accept_nonblock(exception: true)
          client = super
          client == :wait_readable ? client : client.extend(LocalSocket)
        end
      end

      def self.redirect_socket(klass, args)
        if klass == ::TCPServer && app_port?(args.last)
          UNIXServer.new(APP_SOCKET).extend(LocalServer)
        elsif klass == ::TCPSocket && self_connection?(args[0], args[1])
          UNIXSocket.new(APP_SOCKET).extend(LocalClient)
        end
      end

      # TCPServer inherits both constructors from TCPSocket.
      module TCPPatch
        def new(*args, **options)
          DoppelShim.redirect_socket(self, args) || super
        end

        def open(*args, **options)
          socket = DoppelShim.redirect_socket(self, args)
          return super unless socket
          return socket unless block_given?

          begin
            yield socket
          ensure
            socket.close
          end
        end
      end

      module SocketPatch
        def tcp_server_sockets(*args)
          return super unless DoppelShim.app_port?(args.last)

          sockets = [Addrinfo.unix(APP_SOCKET).listen]
          return sockets unless block_given?

          begin
            yield sockets
          ensure
            sockets.each(&:close)
          end
        end

        def tcp(host, port, *args, **options, &block)
          return super unless DoppelShim.self_connection?(host, port)

          ::TCPSocket.open(host, port, &block)
        end
      end

      if REDIRECT
        ::TCPSocket.singleton_class.prepend(TCPPatch)
        ::Socket.singleton_class.prepend(SocketPatch)
      end

      # The monitor can ask for status while any number of waits are
      # outstanding. Only the control thread ever writes to its socket.
      class Idle
        def initialize
          @pending = {}
          @lock = Mutex.new
          @socket = UNIXSocket.new(CONTROL)
          # Avoid activating the default json gem before Bundler reads the
          # application's lockfile. Only the numeric PID is needed at startup.
          @socket.puts %({"hello":"#{Process.pid}"})
          Thread.new { serve }
        end

        def start(what)
          token = Object.new
          @lock.synchronize { @pending[token] = what.encode("UTF-8", invalid: :replace, undef: :replace) }
          token
        end

        def finish(token)
          @lock.synchronize { @pending.delete(token) }
        end

        def close
          @socket.close
        end

        private

        def serve
          waits = []
          loop do
            if waits.any? && @lock.synchronize { @pending.empty? }
              waits.each { |id| @socket.puts JSON.generate(id: id, idle: true) }
              waits.clear
            end
            next unless IO.select([@socket], nil, nil, waits.empty? ? nil : 0.001)

            line = @socket.gets
            break unless line

            require "json" unless defined?(::JSON::Parser)
            msg = JSON.parse(line)
            case msg["op"]
            when "wait"
              waits << msg["id"]
            when "flush"
              # The monitor asks every runtime before shutdown. Only Node has a compile cache.
              @socket.puts JSON.generate(id: msg["id"], idle: true)
            when "status"
              pending = @lock.synchronize { @pending.values }
              @socket.puts JSON.generate(id: msg["id"], idle: pending.empty?, pending: pending)
            end
          end
        rescue IOError, SystemCallError, LoadError
          # The monitor can go away before the app does.
        ensure
          close
        end
      end

      # A prefork worker inherits the descriptor but not the reader thread.
      # Connect synchronously before serving its first request.
      @idle_lock = Mutex.new
      def self.idle
        return if CONTROL.empty? || !in_main_ractor?

        @idle_lock.synchronize do
          if @idle_pid != Process.pid
            @idle_pid = Process.pid
            @idle&.close
            @idle = nil
            @idle = Idle.new
          end
          @idle
        end
      rescue IOError, SystemCallError
        nil
      end

      idle

      def self.begin_request(number, method, path)
        previous = Thread.current[:_doppel_request]
        Thread.current[:_doppel_request] = number if number && number.match?(/\A\d+(?:\.[wp]\d+)?\z/)
        [previous, idle&.start("incoming request #{method} #{path.to_s[0, 120]}")]
      end

      def self.end_request(state)
        return unless state

        Thread.current[:_doppel_request] = state.first
        idle&.finish(state.last)
      end

      # WEBrick normally rewraps Socket descriptors as TCPServer, which
      # cannot resolve addresses on a Unix socket.
      module WEBrickListeners
        def create_listeners(address, port)
          return super unless DoppelShim.app_port?(port)

          [::TCPServer.new(address, port)]
        end
      end

      module WEBrickRequest
        def parse(socket)
          result = super
          number = self["doppel-request"]
          header.delete("doppel-request")
          raw_header.delete_if { |line| line.match?(/\Adoppel-request:/i) }
          Thread.current[:_doppel_webrick] = DoppelShim.begin_request(number, request_method, path)
          result
        end
      end

      module WEBrickServer
        def create_request(config)
          super.extend(WEBrickRequest)
        end

        # access_log runs after the body is written, once per request on a
        # keep-alive connection. run also covers aborted writes.
        def access_log(*args)
          super
        ensure
          doppel_finish_request
        end

        def run(socket)
          super
        ensure
          doppel_finish_request
        end

        private

        def doppel_finish_request
          DoppelShim.end_request(Thread.current[:_doppel_webrick])
          Thread.current[:_doppel_webrick] = nil
        end
      end

      module PumaBinder
        def add_tcp_listener(host, port, latency = true, backlog = 1024)
          return super unless DoppelShim.app_port?(port)

          # Avoid binding both localhost families.
          super("127.0.0.1", port, false, backlog)
        end
      end

      module PumaServer
        def handle_request(*args)
          client = args.find { |arg| arg.is_a?(::Puma::Client) }
          return super unless client

          env = client.env
          state = DoppelShim.begin_request(env.delete("HTTP_DOPPEL_REQUEST"), env["REQUEST_METHOD"], env["PATH_INFO"])
          super
        ensure
          DoppelShim.end_request(state)
        end
      end

      module NetHTTPPatch
        private

        def transport_request(req)
          monitor = DoppelShim.idle
          token = monitor&.start("outgoing request #{req.method} #{req.path.to_s[0, 120]}")
          super
        ensure
          monitor&.finish(token)
        end
      end

      def self.patch_servers
        if defined?(::WEBrick::HTTPServer) && !@webrick_patched
          @webrick_patched = true
          ::WEBrick::Utils.singleton_class.prepend(WEBrickListeners)
          ::WEBrick::HTTPServer.prepend(WEBrickServer)
        end
        if defined?(::Puma::Binder) && !@binder_patched
          @binder_patched = true
          ::Puma::Binder.prepend(PumaBinder)
        end
        if defined?(::Puma::Server) && !::Puma.autoload?(:Server) && !@puma_patched
          @puma_patched = true
          ::Puma::Server.prepend(PumaServer)
        end
        if !CONTROL.empty? && defined?(::Net::HTTP) && !@net_http_patched
          @net_http_patched = true
          ::Net::HTTP.prepend(NetHTTPPatch)
        end
      end
    end

    def self.patch_loaded_stdlibs
      return unless in_main_ractor?

      patch_servers if APP_RUNTIME
      if INITIAL_CLOCK_NS && !@date_patched && defined?(::Date)
        @date_patched = true
        ::Date.singleton_class.prepend(DatePatch)
        ::DateTime.singleton_class.prepend(DateTimePatch) if defined?(::DateTime)
      end
      if INITIAL_SEED && !@random_number_patched && ::Random.respond_to?(:random_number)
        @random_number_patched = true
        ::Random.singleton_class.prepend(RandomNumberPatch)
      end
      if INITIAL_SEED && !@random_default_number_patched && RANDOM_DEFAULT_INSTANCE &&
         RANDOM_DEFAULT_INSTANCE.respond_to?(:random_number)
        @random_default_number_patched = true
        RANDOM_DEFAULT_INSTANCE.singleton_class.prepend(RandomNumberPatch)
      end
      if INITIAL_SEED && !@securerandom_patched && defined?(::SecureRandom)
        @securerandom_patched = true
        ::SecureRandom.singleton_class.prepend(SecureRandomPatch)
      end
      if INITIAL_SEED && !@openssl_patched && defined?(::OpenSSL::Random)
        @openssl_patched = true
        ::OpenSSL::Random.singleton_class.prepend(OpenSSLRandomPatch)
      end
    end

    module RequirePrivatePatch
      private

      def require(name)
        res = super
        DoppelShim.patch_loaded_stdlibs if res
        res
      end
    end

    def self.prepend_kernel_private(mod)
      ::Kernel.prepend(mod)
      ::Object.prepend(mod) unless ::Object.ancestors.include?(mod)
    end

    if INITIAL_CLOCK_NS
      ::Time.singleton_class.prepend(TimePatch)
      ::Process.singleton_class.prepend(ProcessClockPatch)
    end

    if INITIAL_SEED
      ::Random.singleton_class.prepend(RandomClassPatch)
      ::Random.prepend(RandomInitializePatch)
      if ::Random.respond_to?(:seed)
        ::Random.singleton_class.prepend(RandomSeedPatch)
      elsif RANDOM_DEFAULT_INSTANCE
        RANDOM_DEFAULT_INSTANCE.singleton_class.prepend(RandomDefaultInstancePatch)
      end
      prepend_kernel_private(KernelRandPrivatePatch)
      ::Kernel.singleton_class.prepend(KernelRandPublicPatch)
      ::Array.prepend(ArrayRandomPatch)
      if ::Process.respond_to?(:fork)
        ::Process.singleton_class.prepend(ProcessForkPatch)
        prepend_kernel_private(KernelForkPrivatePatch)
        ::Kernel.singleton_class.prepend(KernelForkPublicPatch)
      end
      ::Process.singleton_class.prepend(ProcessSpawnPatch)
      prepend_kernel_private(KernelSpawnPrivatePatch)
      ::Kernel.singleton_class.prepend(KernelSpawnPublicPatch)
      ::IO.singleton_class.prepend(IOPopenPatch)
    end

    patch_loaded_stdlibs
    # Ruby 3.4's bundled_gems aliases Kernel#require when Bundler starts.
    # Leave that alias pointing at Ruby's loader, not our super wrapper.
    ::Object.prepend(RequirePrivatePatch)
    # Loaders such as Zeitwerk alias Kernel.require and then redefine it.
    # A prepended wrapper calling super would re-enter that alias forever.
    class << ::Kernel
      alias_method :doppel_original_require, :require
      private :doppel_original_require

      def require(name)
        res = doppel_original_require(name)
        DoppelShim.patch_loaded_stdlibs if res
        res
      end
    end
  end
end
