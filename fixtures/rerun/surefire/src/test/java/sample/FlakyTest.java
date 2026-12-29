package sample;

import static org.junit.jupiter.api.Assertions.fail;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import org.junit.jupiter.api.DisplayName;
import org.junit.jupiter.api.Nested;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;

class FlakyTest {

    static void once(String name) throws IOException {
        Path p = Path.of(System.getenv("FT_ONCE"), name);
        if (Files.notExists(p)) {
            Files.createFile(p);
            fail("first attempt fails");
        }
    }

    @Test
    void passes() {
    }

    @Test
    void method() throws IOException {
        once("method");
    }

    @ParameterizedTest
    @ValueSource(ints = {1, 2})
    void sums(int a) throws IOException {
        if (a == 2) {
            once("sums");
        }
    }

    @Nested
    class Inner {
        @Test
        @DisplayName("has a display name")
        void named() throws IOException {
            once("named");
        }
    }
}
