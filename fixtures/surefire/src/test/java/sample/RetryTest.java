package sample;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.fail;

import org.junit.jupiter.api.Test;

class RetryTest {

    // Surefire reruns failing tests in the same JVM, so a static counter survives between attempts.
    private static int flakyFailureAttempts;
    private static int flakyErrorAttempts;

    @Test
    void passesOnRetry() {
        flakyFailureAttempts++;
        System.out.println("passesOnRetry attempt " + flakyFailureAttempts);
        assertEquals(2, flakyFailureAttempts, "not warmed up yet");
    }

    @Test
    void throwsOnceThenPasses() {
        flakyErrorAttempts++;
        if (flakyErrorAttempts == 1) {
            throw new IllegalStateException("connection reset on first attempt");
        }
    }

    @Test
    void alwaysFails() {
        fail("this never works");
    }

    @Test
    void throwsUnexpectedException() {
        Object value = null;
        value.toString();
    }
}
