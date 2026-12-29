using System;
using System.IO;
using Xunit;

namespace Sample.Tests;

public class FlakyTests
{
    private static void Once(string name)
    {
        var p = Path.Combine(Environment.GetEnvironmentVariable("FT_ONCE")!, name);
        if (!File.Exists(p))
        {
            File.WriteAllText(p, "");
            Assert.Fail("first attempt fails");
        }
    }

    [Fact]
    public void Passes()
    {
    }

    [Fact]
    public void Method() => Once("method");

    [Theory]
    [InlineData("a (b)")]
    [InlineData("c|d")]
    public void Sums(string s) => Once("sums" + s.Length);

    [Fact(DisplayName = "handles café (naïve) input")]
    public void Named() => Once("named");

    public class Inner
    {
        [Fact]
        public void Deep() => Once("deep");
    }
}
