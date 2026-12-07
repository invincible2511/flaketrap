package sample;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import org.junit.jupiter.api.Disabled;
import org.junit.jupiter.api.DisplayName;
import org.junit.jupiter.api.Nested;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.CsvSource;

class BasicsTest {

    @Test
    void addsNumbers() {
        assertEquals(4, 2 + 2);
    }

    @Test
    void comparesStrings() {
        assertEquals("café", "cafe", "accented greeting should match");
    }

    @Test
    @Disabled("waiting on upstream fix")
    void skippedForNow() {
    }

    @Test
    @DisplayName("handles café naïve input")
    void unicodeDisplayName() {
        assertEquals(4, "café".length());
    }

    @ParameterizedTest
    @CsvSource({"1, 2, 3", "2, 3, 5"})
    void sums(int a, int b, int sum) {
        assertEquals(sum, a + b);
    }

    @Nested
    class WhenEmpty {
        @Test
        void hasNoLength() {
            assertTrue("".isEmpty());
        }
    }
}
