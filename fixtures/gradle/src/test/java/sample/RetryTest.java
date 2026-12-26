package sample;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import org.junit.jupiter.api.Test;

class RetryTest {

    // test-retry reruns failed tests in a fresh test JVM, so the attempt count lives on disk.
    private static final Path COUNTER =
            Path.of(System.getProperty("java.io.tmpdir"), "flaketrap-gradle-flaky.count");

    @Test
    void failsOnceThenPasses() throws IOException {
        boolean firstAttempt = Files.notExists(COUNTER);
        if (firstAttempt) {
            Files.createFile(COUNTER);
            System.out.println("attempt 1 of failsOnceThenPasses");
        }
        assertTrue(!firstAttempt, "first attempt fails");
    }

    @Test
    void alwaysFails() {
        assertEquals(1, 2, "still broken");
    }

    @Test
    void passes() {
        assertEquals(4, 2 + 2);
    }

    @Test
    void throwsUnexpectedly() {
        throw new IllegalStateException("connection pool exhausted");
    }
}
