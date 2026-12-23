# Deployment Checklist

This checklist describes the standard rollout for a production service.
Complete every preflight item before requesting a canary deployment.

## Preflight

- Confirm the database migration has been reviewed and backed up.
- Verify the health check endpoint returns a ready status on every host.
- Check that the on-call rotation has an active primary and secondary.
- Record the current release version and the rollback command.

## Canary rollout

Deploy the new build to one canary host and watch error rate, latency, and
queue depth for fifteen minutes. If all metrics stay inside the service
budget, increase traffic in gradual steps. Announce each step in the release
channel so responders can correlate alerts with the rollout.

## Rollback

If the canary breaches the error budget, stop the rollout immediately and run
the rollback command recorded during preflight. Do not attempt to patch the
canary in place. After rollback, preserve logs and open an incident review
within one business day.

## Notes

The on-call engineer owns the rollout decision. Product owners may pause a
deployment at any time, but only the on-call engineer may authorize an
emergency rollback.
