using System;
using Xunit;

namespace Sample.Tests;

public class CalculatorTests
{
    [Fact]
    public void Adds()
    {
        Assert.Equal(4, 2 + 2);
    }

    [Fact]
    public void FailsWithMessage()
    {
        Assert.Equal(5, 2 + 2);
    }

    [Fact(Skip = "needs a database")]
    public void NeedsDatabase()
    {
    }

    [Fact]
    public void ThrowsUnexpectedly()
    {
        throw new InvalidOperationException("connection pool exhausted");
    }

    [Theory]
    [InlineData(1, 2, 3)]
    [InlineData(2, 3, 5)]
    public void Sums(int a, int b, int expected)
    {
        Assert.Equal(expected, a + b);
    }

    [Fact(DisplayName = "handles café naïve input")]
    public void UnicodeDisplayName()
    {
        Assert.Equal(4, "café".Length);
    }

    public class WhenEmpty
    {
        [Fact]
        public void IsEmpty()
        {
            Assert.Empty(string.Empty);
        }
    }
}
