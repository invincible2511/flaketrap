---
title: Find and quarantine flaky RSpec tests
description: Use rspec_junit_formatter and flaketrap to detect flaky RSpec examples, and see why rspec-retry hides them.
sidebar:
  label: RSpec
---

RSpec needs [rspec_junit_formatter](https://github.com/sj26/rspec_junit_formatter):

```ruby
# Gemfile
gem "rspec_junit_formatter", group: :test
```

```sh
flaketrap run -suite app -junit 'reports/*.xml' -ingest -- \
  bundle exec rspec --format progress --format RspecJunitFormatter --out reports/unit.xml
```

## rspec-retry hides flakes

With rspec-retry, an example that fails and then passes looks like a plain pass in the report. To find flaky tests, let flaketrap [run the failed tests again](/flaketrap/tasks/rerun/) instead, or retry the CI job. Either way it sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Skip a quarantined test

```sh
flaketrap quarantine export -suite app -format rspec -o spec/quarantine.rb
```

```ruby
QUARANTINED = [
  "Retry fails on every attempt",
].freeze

RSpec.configure do |config|
  config.filter_run_excluding full_description: ->(d) { QUARANTINED.include?(d) }
end
```

Load that file from `spec_helper.rb` with `require_relative "quarantine"`. Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
