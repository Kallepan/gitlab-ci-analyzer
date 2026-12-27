import { useEffect, useMemo, useState } from "react";
import {
  api,
  OptimizationFinding,
  OptimizationLocation,
  OptimizationReport,
  Pipeline,
  Project,
} from "../api";

interface Props {
  project: Project;
  pipeline: Pipeline | null;
}

const CATEGORIES = ["All", "DRY", "DAG", "Performance", "Maintainability"] as const;

function severityClass(sev: OptimizationFinding["severity"]): string {
  if (sev === "high") return "danger";
  if (sev === "medium") return "warn";
  return "ok";
}

function formatLocation(loc: OptimizationLocation): string {
  if (!loc.file) return loc.jobName || "unknown";
  if (loc.startLine <= 0) return `${loc.file}${loc.jobName ? ` (${loc.jobName})` : ""}`;
  const range = loc.endLine > loc.startLine ? `L${loc.startLine}-L${loc.endLine}` : `L${loc.startLine}`;
  return `${loc.file}:${range}${loc.jobName ? ` (${loc.jobName})` : ""}`;
}

export default function OptimizationEngineView({ project, pipeline }: Props) {
  const ref = pipeline?.ref || project.default_branch || "HEAD";
  const sha = pipeline?.sha || "";
  const pipelineId = pipeline?.id;

  const [report, setReport] = useState<OptimizationReport | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [categoryFilter, setCategoryFilter] = useState<(typeof CATEGORIES)[number]>("All");
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const forceRefresh = refreshTick > 0;
    setLoading(true);
    setError(null);

    api
      .optimize(project.id, ref, sha, pipelineId, forceRefresh, controller.signal)
      .then((res) => {
        setReport(res);
        setExpandedId(res.findings[0]?.id ?? null);
      })
      .catch((err: unknown) => {
        if (err instanceof DOMException && err.name === "AbortError") {
          return;
        }
        setError(err instanceof Error ? err.message : "Failed to run optimization engine");
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      });

    return () => controller.abort();
  }, [project.id, ref, sha, pipelineId, refreshTick]);

  const filtered = useMemo(() => {
    if (!report) return [];
    if (categoryFilter === "All") return report.findings;
    return report.findings.filter((f) => f.category === categoryFilter);
  }, [report, categoryFilter]);

  const copyYAML = (finding: OptimizationFinding) => {
    if (!finding.suggestedYAML) return;
    navigator.clipboard
      ?.writeText(finding.suggestedYAML)
      .then(() => {
        setCopiedId(finding.id);
        window.setTimeout(() => setCopiedId((cur) => (cur === finding.id ? null : cur)), 1500);
      })
      .catch(() => {});
  };

  return (
    <div>
      <div className="card-header">
        <div>
          <h2 style={{ margin: 0 }}>
            DRY &amp; Optimization Engine — {project.path_with_namespace}{" "}
            <span className="mono">({ref}{pipeline ? ` · #${pipeline.iid}` : ""})</span>
          </h2>
          <div className="muted">
            100% deterministic local YAML AST analysis{pipeline ? " enriched with Pipeline X-Ray timings" : ""}. Zero external LLM or network calls.
          </div>
        </div>
        <div className="actions" style={{ marginTop: 0 }}>
          {report?.deterministicOnly && (
            <span className="badge ok">100% Local &amp; Deterministic</span>
          )}
          <button
            type="button"
            className="btn"
            disabled={loading}
            onClick={() => setRefreshTick((n) => n + 1)}
          >
            {loading ? "Analyzing…" : "Re-run Analysis"}
          </button>
        </div>
      </div>

      {error && <div className="banner error">{error}</div>}

      {loading && !report && (
        <div className="muted" style={{ padding: "1.5rem 0" }}>
          Running deterministic AST, DAG, and performance analyzers…
        </div>
      )}

      {report && (
        <>
          <div className="kpi-grid">
            <div className="kpi-card">
              <div className="meta-label">Total Findings</div>
              <div className="kpi-value">{report.summary.totalFindings}</div>
              <div className="list-item-sub">
                {report.summary.highCount} high · {report.summary.mediumCount} medium ·{" "}
                {report.summary.lowCount} low
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Est. Lines Saved</div>
              <div className="kpi-value">{report.summary.estimatedLinesSaved}</div>
              <div className="list-item-sub">Via DRY extraction</div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">Est. Time Saved</div>
              <div className="kpi-value">
                {report.summary.estimatedSecondsSaved > 0
                  ? `${report.summary.estimatedSecondsSaved.toFixed(1)}s`
                  : "—"}
              </div>
              <div className="list-item-sub">
                {pipeline ? `From pipeline #${pipeline.iid} timings` : "Select a pipeline for timings"}
              </div>
            </div>
            <div className="kpi-card">
              <div className="meta-label">LLM Advisor</div>
              <div className="kpi-value">{report.advisorEnabled ? "On" : "Off"}</div>
              <div className="list-item-sub">Disabled by default (ADR-0006)</div>
            </div>
          </div>

          <div className="tabs" style={{ margin: "1rem 0 0.75rem" }}>
            {CATEGORIES.map((cat) => {
              const count =
                cat === "All"
                  ? report.summary.totalFindings
                  : (report.summary.byCategory[cat] ?? 0);
              return (
                <button
                  key={cat}
                  type="button"
                  className={`tab ${categoryFilter === cat ? "active" : ""}`}
                  style={{ padding: "0.38rem 0.75rem", fontSize: "0.82rem" }}
                  onClick={() => setCategoryFilter(cat)}
                >
                  {cat} ({count})
                </button>
              );
            })}
          </div>

          {filtered.length === 0 ? (
            <div className="callout">
              No {categoryFilter === "All" ? "" : `${categoryFilter} `}findings detected — config looks clean!
            </div>
          ) : (
            <div className="findings-list">
              {filtered.map((f) => {
                const isOpen = expandedId === f.id;
                return (
                  <article key={f.id} className="finding-card">
                    <button
                      type="button"
                      className="finding-head"
                      onClick={() => setExpandedId(isOpen ? null : f.id)}
                    >
                      <div>
                        <div className="finding-title">
                          <span className={`badge ${severityClass(f.severity)}`}>
                            {f.severity}
                          </span>
                          <span className="mono muted">{f.ruleID}</span>
                          <strong>{f.title}</strong>
                        </div>
                        <div className="list-item-sub" style={{ marginTop: "0.25rem" }}>
                          {f.category} · confidence: {f.confidence}
                          {f.estimatedLinesSaved ? ` · ~${f.estimatedLinesSaved} lines` : ""}
                          {f.estimatedSecondsSaved ? ` · ~${f.estimatedSecondsSaved}s` : ""}
                        </div>
                      </div>
                      <span className="muted">{isOpen ? "▾" : "▸"}</span>
                    </button>

                    {isOpen && (
                      <div className="finding-body">
                        <p>{f.summary}</p>
                        <p>
                          <strong>Recommendation:</strong> {f.recommendation}
                        </p>
                        {f.caveat && <div className="banner">{f.caveat}</div>}

                        {f.locations.length > 0 && (
                          <div className="badges" style={{ marginTop: "0.65rem" }}>
                            {f.locations.map((loc, idx) => (
                              <span key={`${loc.file}-${loc.startLine}-${idx}`} className="badge mono">
                                {formatLocation(loc)}
                              </span>
                            ))}
                          </div>
                        )}

                        {f.suggestedYAML && (
                          <div style={{ marginTop: "0.75rem" }}>
                            <div className="card-header" style={{ marginBottom: "0.35rem" }}>
                              <span className="muted">Deterministic Refactor Suggestion</span>
                              <button
                                type="button"
                                className="btn"
                                style={{ padding: "0.25rem 0.6rem", fontSize: "0.76rem" }}
                                onClick={() => copyYAML(f)}
                              >
                                {copiedId === f.id ? "Copied" : "Copy YAML"}
                              </button>
                            </div>
                            <pre className="yaml-snippet mono">{f.suggestedYAML}</pre>
                          </div>
                        )}
                      </div>
                    )}
                  </article>
                );
              })}
            </div>
          )}
        </>
      )}
    </div>
  );
}
