def once(name)
  path = File.join(ENV.fetch("FT_ONCE"), name)
  first = !File.exist?(path)
  File.write(path, "") if first
  expect(first).to eq(false)
end

RSpec.describe "Calculator" do
  it("passes") {}
  it("adds 1+1 = $2 \"q\" 's' café") { once("adds") }

  describe "#sub (nested)" do
    it("works?") { once("nested") }
  end
end
