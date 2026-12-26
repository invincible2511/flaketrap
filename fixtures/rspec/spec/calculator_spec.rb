require "calculator"

RSpec.describe Calculator do
  let(:calc) { Calculator.new }

  describe "#add" do
    it "adds two numbers" do
      expect(calc.add(1, 2)).to eq(3)
    end

    it "fails with an assertion message" do
      expect(calc.add(2, 2)).to eq(5)
    end

    it "is pending a database" do
      skip "needs a database"
    end

    it "raises an unexpected error" do
      raise "connection pool exhausted"
    end

    [[1, 2, 3], [2, 3, 5]].each do |a, b, sum|
      it "with #{a} and #{b} returns #{sum}" do
        expect(calc.add(a, b)).to eq(sum)
      end
    end
  end

  context "when empty" do
    context "nested context" do
      it "handles café naïve input" do
        expect("café naïve".length).to eq(10)
      end
    end
  end
end
