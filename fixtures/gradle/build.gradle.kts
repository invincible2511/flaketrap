plugins {
    java
    id("org.gradle.test-retry") version "1.6.6"
}

repositories {
    mavenCentral()
}

dependencies {
    testImplementation(platform("org.junit:junit-bom:5.14.5"))
    testImplementation("org.junit.jupiter:junit-jupiter")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

tasks.withType<JavaCompile>().configureEach {
    options.release.set(21)
    options.encoding = "UTF-8"
}

tasks.test {
    useJUnitPlatform()
    retry {
        maxRetries.set(2)
    }
    // -PmergeReruns=true writes the Surefire-style flakyFailure / rerunFailure report.
    reports.junitXml.mergeReruns.set(
        providers.gradleProperty("mergeReruns").map(String::toBoolean).orElse(false)
    )
}
