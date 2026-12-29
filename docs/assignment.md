---
type: reference
audience: [reviewers]
---

# Assignment brief

The take-home brief this repository answers, kept as received.

```text
Principal Infrastructure and Site Reliability Engineer -
Take-Home Assessment
Overview
Build a production-ready backend service that integrates with a third-party API while
demonstrating best practices in observability, reliability, and operational excellence. Using AI to
build a project, try and demonstrate everything you’ve learned while building applications and
deploying them.
Programming Language: Any. Go is strongly preferred, Python is also fine.
FULL AI usage is strongly encouraged to shorten the time this task takes. You may use
any AI tooling you wish. Code that looks like it was written by AI is perfectly acceptable as long
as it performs as expected.
You must include all prompts and conversations you use in the final submission!
We will run your project locally. We might ask you detailed questions about specific choices you
made, or to work on it further in a live interview.
The Challenge
You are welcome to use any free API, it does not have to be weather focused. We’re focused on
reviewing all the patterns you implement around the calls to the third party, response to the user.
Some examples:
Create a Music Lookup service with MusicBrainz
Create a Weather Lookup service with OpenWeather
The service should:
1. Accepts requests for sending onto the vendor API
2. Caches responses appropriately
3. Implements comprehensive observability
4. Handles failures gracefully
5. Bonus: log responses to a database table using mysql or postgres, and instrument the
connection
Spend up to 90 minutes on this assignment. The more you speed yourself up with AI the better.
You can provide your solution as a ZIP file, or push your solution to any source control
repository.
We will read your project and attempt to run it, checking endpoints like /metrics.
This is intentionally open ended. We’re looking to see what sort of patterns you’ve seen for
making a robust, observable, API in production, with as much safety and guards as you can
think of. We want to see your chain of prompts and outcome.
API Endpoints
Your service should expose endpoints. Examples might be:
GET /weather/{location}
GET /music/{genre}
Then you will need the usuals:
GET /health
●
Returns service health status
GET /metrics
●
Exposes Prometheus-compatible metrics
```
