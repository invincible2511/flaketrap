require "tmpdir"

# rspec-retry repeats the example in the same process, but the file keeps the
# fail-once behaviour identical to the other fixtures.
COUNTER = File.join(Dir.tmpdir, "flaketrap-rspec-flaky.count")

RSpec.describe "Retry", retry: 3 do
  it "fails once then passes" do
    first_attempt = !File.exist?(COUNTER)
    File.write(COUNTER, "") if first_attempt
    expect(first_attempt).to eq(false)
  end

  it "fails on every attempt" do
    expect(false).to eq(true)
  end
end
