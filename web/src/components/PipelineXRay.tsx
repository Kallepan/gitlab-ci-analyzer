import { useEffect, useMemo, useState } from "react";
import { api, JobBreakdown, Pipeline, PipelineXRay, Project } from "../api";

interface Props {
  project: Project;
  pipeline: Pipeline;
}

type ViewMode = "waterfall" | "compare";

const PHASE_META: Record<string, { label: string; color: string; description: string }> = {
  queueing: {
    label: "Queueing",
    color: "#fbbf24",
    description: "Time spent waiting for an available GitLab Runner before the job started (queued_duration).",
  },
  prepare: {
    label: "Prepare / Image",
    color: "#a78bfa",
    description: "Setting up the executor environment and pulling container images (prepare_executor, prepare_script).",
  },
  sources: {
    label: "Git Sources",
    color: "#60a5fa",
    description: "Cloning or fetching the repository and checking out the pipeline commit (get_sources).",
  },
  cache_restore: {
    label: "Cache Restore",
    color: "#2dd4bf",
    description: "Downloading and extracting configured CI cache archives before scripts run (restore_cache).",
  },
  artifacts_download: {
    label: "Artifacts Down",
    color: "#22d3ee",
    description: "Downloading artifacts produced by earlier jobs or dependencies (download_artifacts).",
  },
  script: {
    label: "Script",
    color: "#34d399",
    description: "Executing your job's before_script and script commands (step_script, build_script).",
  },
  after_script: {
    label: "After Script",
    color: "#4ade80",
    description: "Running commands defined in after_script after the main script finishes (after_script).",
  },
  cache_archive: {
    label: "Cache Archive",
    color: "#0d9488",
    description: "Archiving and uploading updated CI caches back to cache storage (archive_cache).",
  },
  artifacts_upload: {
    label: "Artifacts Up",
    color: "#0891b2",
    description: "Uploading job artifacts to GitLab after job completion (upload_artifacts_on_success / failure).",
  },
  cleanup: {
    label: "Cleanup",
    color: "#94a3b8",
    description: "Removing temporary file-type CI variables and workspace cleanup (cleanup_file_variables).",
  },
  custom: {
    label: "Custom",
    color: "#f472b6",
    description: "User- or tool-defined custom collapsible log sections emitted during the job.",
  },
  unattributed: {
    label: "Unattributed",
    color: "#475569",
    description: "Remaining job wall-clock time outside top-level Runner section markers (e.g. gaps or missing markers).",
  },
};

function phaseColor(category: string): string {
  return PHASE_META[category]?.color ?? "#64748b";
}

function formatDuration(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return "0s";
  if (sec < 60) return `${sec.toFixed(sec < 10 ? 1 : 0)}s`;
  const m = Math.floor(sec / 60);
  const s = Math.round(sec % 60);
  if (m < 60) return s > 0 ? `${m}m ${s}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return `${h}h ${remM}m`;
}

function statusClass(status: string): string {
  if (status === "success") return "ok";
  if (status === "failed" || status === "canceled") return "danger";
  return "warn";
}

function jobOverhead(job: JobBreakdown): number {
  return job.phases
    .filter((p) =>
      [
        "prepare",
        "sources",
        "cache_restore",
        "artifacts_download",
        "cache_archive",
        "artifacts_upload",
        "cleanup",
      ].includes(p.category)
    )
    .reduce((acc, p) => acc + p.durationSeconds, 0);
}

export default function PipelineXRayView({ project, pipeline }: Props) {
  const [data, setData] = useState<PipelineXRay | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<ViewMode>("waterfall");
  const [expandedJobId, setExpandedJobId] = useState<number | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const forceRefresh = refreshTick > 0;
    setLoading(true);
    setError(null);
    setExpandedJobId(null);

    api
      .pipelineXRay(project.id, pipeline.id, forceRefresh, controller.signal)
      .then((res) => {
        setData(res);
      })
      .catch((err: unknown) => {
        if (err instanceof DOMException && err.name === "AbortError") {
          return;
        }
        setError(err instanceof Error ? err.message : "Failed to analyze pipeline traces");
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      });

    return () => controller.abort();
  }, [project.id, pipeline.id, refreshTick]);

  const scaleMax = useMemo(() => {
    if (!data || data.jobs.length === 0) return 1;
    if (viewMode === "waterfall") {
      const maxEnd = Math.max(
        data.summary.wallClockSeconds,
        ...data.jobs.map((j) => j.offsetSeconds + j.totalSeconds)
      );
      return Math.max(maxEnd, 1);
    }
    return Math.max(...data.jobs.map((j) => j.totalSeconds), 1);
  }, [data, viewMode]);

  const activeLegendCategories = useMemo(() => {
    if (!data) return [];
    const present = new Set(data.summary.phaseTotals.map((p) => p.category));
    return Object.keys(PHASE_META).filter((c) => present.has(c));
  }, [data]);

  const bottleneckJob = useMemo(() => {
    if (!data || data.jobs.length === 0) return null;
    const candidates = data.jobs.filter((j) => j.totalSeconds > 0);
    if (candidates.length === 0) return null;
    return [...candidates].sort((a, b) => b.totalSeconds - a.totalSeconds)[0];
  }, [data]);

  const totalAccounted =
    (data?.summary.totalRunnerSeconds ?? 0) + (data?.summary.totalQueueSeconds ?? 0);
  const overheadPct =
    totalAccounted > 0
      ? Math.round(((data?.summary.totalOverheadSeconds ?? 0) / totalAccounted) * 100)
      : 0;
  const scriptPct =
    totalAccounted > 0
      ? Math.round(((data?.summary.totalScriptSeconds ?? 0) / totalAccounted) * 100)
      : 0;

  return (
    <div>
      <div className="card-header">
        <div>
          <h2 style={{ margin: 0 }}>
            Pipeline X-Ray — {project.path_with_namespace}{" "}
            <span className="mono">#{pipeline.iid}</span>
          </h2>
          <div className="muted">
            On-demand O(1) streaming trace parse (ANSI <span className="mono">section_start</span> /{" "}
            <span className="mono">section_end</span>). Raw logs are never stored.
          </div>
        </div>
        <div className="actions" style={{ marginTop: 0 }}>
          <div className="segmented" role="group" aria-label="Chart view mode">
            <button
              type="button"
              className={`seg-btn ${viewMode === "waterfall" ? "active" : ""}`}
              onClick={() => setViewMode("waterfall")}
            >
              Waterfall Timeline
            </button>
            <button
              type="button"
              className={`seg-btn ${viewMode === "compare" ? "active" : ""}`}
              onClick={() => setViewMode("compare")}
            >
              Compare Durations
            </button>
          </div>
          <button
            type="button"
            className="btn"
            disabled={loading}
            onClick={() => setRefreshTick((n) => n + 1)}
          >
            {loading ? "Streaming…" : "Re-scan Traces"}
          </button>
        </div>
      </div>

      {error && <div className="banner error">{error}</div>}

      {loading && !data && (
        <div className="muted" style={{ padding: "1.5rem 0" }}>
          Streaming job traces and computing phase breakdowns…
        </div>
      )}

      {data && (
        <>
          <div className="kpi-grid">
            <div className="kpi-card">
              <div className="meta-label">Wall-Clock Duration</div>
              <div className="kpi-value">{formatDuration(data.summary.wallClockSeconds)}</div>
              <div className="list-item-sub">
                {data.summary.totalJobs} jobs across {data.stages.length} stages
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Total Runner Time</div>
              <div className="kpi-value">{formatDuration(data.summary.totalRunnerSeconds)}</div>
              <div className="list-item-sub">
                Queue wait: {formatDuration(data.summary.totalQueueSeconds)}
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Runner Overhead</div>
              <div className="kpi-value">{overheadPct}%</div>
              <div className="list-item-sub">
                {formatDuration(data.summary.totalOverheadSeconds)} (image, git, cache, artifacts)
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Script Execution</div>
              <div className="kpi-value">{scriptPct}%</div>
              <div className="list-item-sub">
                {formatDuration(data.summary.totalScriptSeconds)} in <span className="mono">step_script</span>
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Trace Cache</div>
              <div className="kpi-value">
                {data.summary.cachedJobs} / {data.summary.analyzedJobs}
              </div>
              <div className="list-item-sub">
                {data.summary.fetchedJobs} streamed
                {data.summary.traceUnavailableJobs > 0
                  ? ` · ${data.summary.traceUnavailableJobs} unavailable`
                  : ""}
              </div>
            </div>
          </div>

          {bottleneckJob && (
            <div className="callout">
              <strong>Slowest job:</strong> <span className="mono">{bottleneckJob.name}</span> (
              {formatDuration(bottleneckJob.totalSeconds)} total,{" "}
              {formatDuration(jobOverhead(bottleneckJob))} runner overhead,{" "}
              {formatDuration(bottleneckJob.queueSeconds)} queue wait).
            </div>
          )}

          {activeLegendCategories.length > 0 && (
            <div className="legend">
              {activeLegendCategories.map((cat) => {
                const meta = PHASE_META[cat];
                const total = data.summary.phaseTotals.find((p) => p.category === cat)?.durationSeconds ?? 0;
                return (
                  <span
                    key={cat}
                    className="legend-item legend-has-tooltip"
                    tabIndex={0}
                    aria-label={`${meta.label}: ${meta.description}`}
                  >
                    <span className="legend-swatch" style={{ background: phaseColor(cat) }} />
                    {meta.label}
                    <span className="legend-tooltip" role="tooltip">
                      <strong>
                        {meta.label}
                        {total > 0 ? ` · ${formatDuration(total)}` : ""}
                      </strong>
                      <span>{meta.description}</span>
                    </span>
                  </span>
                );
              })}
            </div>
          )}

          <div className="waterfall">
            <div className="waterfall-axis">
              <span>Job / Stage</span>
              <div className="axis-ticks">
                <span>0s</span>
                <span>{formatDuration(scaleMax / 2)}</span>
                <span>{formatDuration(scaleMax)}</span>
              </div>
              <span style={{ textAlign: "right" }}>Total</span>
            </div>

            {data.jobs.map((job) => {
              const isExpanded = expandedJobId === job.jobID;
              const offsetPct =
                viewMode === "waterfall" ? (job.offsetSeconds / scaleMax) * 100 : 0;
              const widthPct =
                job.totalSeconds > 0
                  ? Math.max((job.totalSeconds / scaleMax) * 100, 0.8)
                  : 0;

              return (
                <div key={job.jobID} className="wf-group">
                  <button
                    type="button"
                    className={`wf-row ${isExpanded ? "expanded" : ""}`}
                    onClick={() => setExpandedJobId(isExpanded ? null : job.jobID)}
                  >
                    <div className="wf-job">
                      <div className="wf-job-name">
                        <span className={`dot ${statusClass(job.status)}`} title={job.status} />
                        <strong title={job.name}>{job.name}</strong>
                      </div>
                      <div
                        className="list-item-sub"
                        title={`${job.stage}${job.runnerName ? ` · ${job.runnerName}` : ""}${job.fromCache ? " · cached" : ""}`}
                      >
                        {job.stage}
                        {job.runnerName ? ` · ${job.runnerName}` : ""}
                        {job.fromCache ? " · cached" : ""}
                      </div>
                    </div>

                    <div className="wf-track">
                      {job.totalSeconds > 0 && (
                        <div
                          className="wf-bar"
                          style={{
                            left: `${Math.min(offsetPct, 99)}%`,
                            width: `${Math.min(widthPct, 100 - Math.min(offsetPct, 99))}%`,
                          }}
                        >
                          {job.phases.map((p) => {
                            const segPct = (p.durationSeconds / job.totalSeconds) * 100;
                            return (
                              <div
                                key={p.category}
                                className="wf-segment"
                                style={{
                                  width: `${segPct}%`,
                                  background: phaseColor(p.category),
                                }}
                                title={`${p.label}: ${formatDuration(p.durationSeconds)}`}
                              />
                            );
                          })}
                        </div>
                      )}
                    </div>

                    <div className="wf-duration mono">{formatDuration(job.totalSeconds)}</div>
                  </button>

                  {isExpanded && (
                    <div className="wf-details">
                      <div className="badges" style={{ marginBottom: "0.65rem" }}>
                        <span className={`badge ${statusClass(job.status)}`}>{job.status}</span>
                        <span className="badge">Queue: {formatDuration(job.queueSeconds)}</span>
                        <span className="badge">Run: {formatDuration(job.durationSeconds)}</span>
                        <span className="badge">
                          Unattributed: {formatDuration(job.unattributedSeconds)}
                        </span>
                        {job.fromCache && <span className="badge ok">From SQLite Cache</span>}
                      </div>

                      {job.traceNote && <div className="muted">{job.traceNote}</div>}

                      {job.sections.length > 0 && (
                        <table>
                          <thead>
                            <tr>
                              <th>Section</th>
                              <th>Phase</th>
                              <th>Duration</th>
                              <th>% of Job</th>
                            </tr>
                          </thead>
                          <tbody>
                            {job.sections.map((sec, idx) => {
                              const pct =
                                job.durationSeconds > 0
                                  ? (sec.durationSeconds / job.durationSeconds) * 100
                                  : 0;
                              return (
                                <tr key={`${sec.name}-${sec.startTS}-${idx}`}>
                                  <td
                                    className="mono"
                                    style={{ paddingLeft: `${0.6 + sec.depth * 1.1}rem` }}
                                  >
                                    {sec.depth > 0 ? "↳ " : ""}
                                    {sec.name}
                                    {sec.unclosed ? " (unclosed)" : ""}
                                  </td>
                                  <td title={PHASE_META[sec.category]?.description}>
                                    <span className="legend-item">
                                      <span
                                        className="legend-swatch"
                                        style={{ background: phaseColor(sec.category) }}
                                      />
                                      {PHASE_META[sec.category]?.label ?? sec.category}
                                    </span>
                                  </td>
                                  <td className="mono">{formatDuration(sec.durationSeconds)}</td>
                                  <td className="mono">{pct.toFixed(1)}%</td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </>
      )}
    </div>
  );
}
