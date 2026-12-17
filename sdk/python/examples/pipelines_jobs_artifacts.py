"""Example: create a pipeline, run it, wait, read logs, and list artifacts.

Run against a daemon::

    python examples/pipelines_jobs_artifacts.py --addr 127.0.0.1:4242

The ``run_example(client)`` helper is also exercised by the SDK test suite
against the deterministic fake HTTP server.
"""

from __future__ import annotations

import argparse
from typing import Any

from sandman import (
    ArtifactDeclaration,
    BadRequestError,
    Input,
    JobQuery,
    LogQuery,
    NotFoundError,
    PipelineSpec,
    ResourceRequests,
    Sandman,
    Transform,
)


def build_spec(pipeline_name: str = "train-example", repo: str = "raw-data") -> PipelineSpec:
    """Build the typed pipeline specification used by the example."""

    return PipelineSpec(
        name=pipeline_name,
        description="train on raw-data",
        input=Input(name="training_files", repo=repo, glob="/*"),
        transform=Transform(
            image="python:3.12-slim",
            cmd=[
                "sh",
                "-c",
                "echo hello-from-sandman-python-sdk; echo report-data > report.txt",
            ],
            resource_requests=ResourceRequests(cpu=1, memory="256M", disk="1G"),
        ),
        output_branch="master",
    )


def run_example(
    client: Any,
    *,
    repo_name: str = "raw-data",
    pipeline_name: str = "train-example",
    wait_timeout: float = 60.0,
) -> tuple[Any, Any, Any]:
    """Create inputs/pipeline, run once, wait, read logs, and list artifacts."""

    try:
        repo = client.repos.open(repo_name)
    except NotFoundError:
        repo = client.repos.create(repo_name)

    existing = {info.name for info in client.pipelines.list()}
    created = pipeline_name not in existing
    if created:
        client.pipelines.create(build_spec(pipeline_name, repo_name))

    try:
        repo.head("master")
    except (NotFoundError, BadRequestError):
        # An empty repository has no master head yet. Committing now also
        # triggers the freshly created pipeline over its first input commit.
        with repo.commit(description="example input") as tx:
            tx.put_text("sample.csv", "a,b\n1,2\n")

    if created:
        triggered = list(
            client.jobs.iter(JobQuery(pipeline=pipeline_name), page_size=10)
        )
        job = triggered[0] if triggered else client.pipelines.run(pipeline_name)
    else:
        job = client.pipelines.run(pipeline_name)
    terminal = client.jobs.wait(job.id, timeout=wait_timeout)

    logs = client.jobs.logs(LogQuery(job_id=terminal.id, limit=100))
    client.jobs.declare_artifacts(
        terminal.id, ArtifactDeclaration(paths=["report.txt"], source="out")
    )
    artifacts = client.jobs.artifacts(terminal.id)
    return terminal, logs, artifacts


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--addr", default=None, help="daemon address (host:port or URL)")
    parser.add_argument("--repo", default="raw-data")
    parser.add_argument("--pipeline", default="train-example")
    args = parser.parse_args(argv)

    with Sandman(addr=args.addr) as client:
        terminal, logs, artifacts = run_example(
            client, repo_name=args.repo, pipeline_name=args.pipeline
        )
        print(f"job {terminal.id}: {terminal.state}")
        for line in logs.lines:
            print(f"log: {line}")
        for artifact in artifacts.artifacts:
            print(f"artifact: {artifact.path} ({artifact.size} bytes, {artifact.availability})")
    return 0


if __name__ == "__main__":  # pragma: no cover - manual run
    raise SystemExit(main())
