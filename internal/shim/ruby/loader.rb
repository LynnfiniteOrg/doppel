# frozen_string_literal: true

# doppel's Ruby runtime shim, loaded via RUBYLIB and RUBYOPT="-rdoppel_shim".
# The shim itself is @SHIM_BODY@ next to this file. Ruby parses it once
# per Ruby build and keeps the compiled code beside it, so later processes
# skip that work. DOPPEL_INTERNAL_RUBY_SHIM=source loads it from source.

return if defined?(::DoppelShim::INSTALLED)

doppel_body = File.join(__dir__, "@SHIM_BODY@")
doppel_iseq = nil
if ENV["DOPPEL_INTERNAL_RUBY_SHIM"] != "source" && defined?(::RubyVM::InstructionSequence.load_from_binary) &&
   defined?(::RubyVM::InstructionSequence.compile_file)
  begin
    doppel_key = [doppel_body, RUBY_ENGINE, RUBY_VERSION, RUBY_PATCHLEVEL, RUBY_REVISION, RUBY_PLATFORM,
                  ::RubyVM::InstructionSequence.compile_option.sort].inspect
    doppel_cache = "#{doppel_body}.#{RUBY_ENGINE}-#{RUBY_VERSION}-#{RUBY_PATCHLEVEL}-#{RUBY_PLATFORM}.iseq"
    begin
      bin = File.binread(doppel_cache)
      if ::RubyVM::InstructionSequence.load_from_binary_extra_data(bin) == doppel_key
        doppel_iseq = ::RubyVM::InstructionSequence.load_from_binary(bin)
      end
    rescue SystemCallError, IOError, StandardError
      doppel_iseq = nil
    end
    unless doppel_iseq
      doppel_iseq = ::RubyVM::InstructionSequence.compile_file(doppel_body)
      tmp = nil
      begin
        bin = doppel_iseq.to_binary(doppel_key)
        name = "#{doppel_cache}.#{Process.pid}.tmp"
        File.open(name, File::WRONLY | File::CREAT | File::EXCL | File::BINARY, 0o644) do |f|
          tmp = name
          f.write(bin)
        end
        File.rename(tmp, doppel_cache)
        tmp = nil
      rescue SystemCallError, IOError, StandardError
        # A read-only or shared directory keeps working from the source.
      ensure
        begin
          File.unlink(tmp) if tmp
        rescue SystemCallError
          nil
        end
      end
    end
  rescue SyntaxError, SystemCallError, IOError, StandardError
    doppel_iseq = nil
  end
end

if doppel_iseq
  doppel_iseq.eval
else
  load doppel_body
end
