import { useEffect, useMemo, useRef, useState } from "react";
import {
  api,
  KeyProvenance,
  Pipeline,
  Project,
  SourceLocation,
  SourceMapReport,
} from "../api";

interface Props {
  project: Project;
  pipeline: Pipeline | null;
}

type ViewerMode = "source" | "merged";

function kindBadgeClass(kind: SourceLocation["kind"]): string {
  switch (kind) {
    case "direct":
    case "included":
      return "ok";
    case "external":
      return "warn";
    default:
      return "";
  }
}

function formatLoc(loc: SourceLocation): string {
  if (!loc.file || loc.kind === "external") return loc.file || "external/unresolved";
  const prefix = loc.project ? `${loc.project}:` : "";
  if (loc.startLine <= 0) return `${prefix}${loc.file}`;
  if (loc.endLine > loc.startLine) {
    return `${prefix}${loc.file}:L${loc.startLine}-L${loc.endLine}`;
  }
  return `${prefix}${loc.file}:L${loc.startLine}`;
}

function fileKey(file: string, project?: string): string {
  return project ? `${project}:${file}` : file;
}

export default function ConfigSourceMapView({ project, pipeline }: Props) {
  const ref = pipeline?.ref || project.default_branch || "HEAD";
  const sha = pipeline?.sha || "";

  const [report, setReport] = useState<SourceMapReport | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  const [jobFilter, setJobFilter] = useState("");
  const [showHidden, setShowHidden] = useState(false);
  const [selectedJobName, setSelectedJobName] = useState<string | null>(null);
  const [selectedKey, setSelectedKey] = useState<KeyProvenance | null>(null);
  const [viewerMode, setViewerMode] = useState<ViewerMode>("source");
  const [activeFileKey, setActiveFileKey] = useState<string | null>(null);
  const [activeHighlightLoc, setActiveHighlightLoc] = useState<SourceLocation | null>(null);

  const highlightRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    const forceRefresh = refreshTick > 0;
    setLoading(true);
    setError(null);

    api
      .sourceMap(project.id, ref, sha, forceRefresh, controller.signal)
      .then((res) => {
        setReport(res);
        setActiveFileKey(res.entryFile || (res.files[0] ? fileKey(res.files[0].path, res.files[0].project) : null));
        const firstJob = res.jobs.find((j) => !j.isHidden) ?? res.jobs[0] ?? null;
        setSelectedJobName(firstJob?.jobName ?? null);
        setSelectedKey(null);
        setActiveHighlightLoc(firstJob?.definedAt ?? null);
      })
      .catch((err: unknown) => {
        if (err instanceof DOMException && err.name === "AbortError") {
          return;
        }
        setError(err instanceof Error ? err.message : "Failed to load source map");
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      });

    return () => controller.abort();
  }, [project.id, ref, sha, refreshTick]);

  useEffect(() => {
    if (highlightRef.current) {
      highlightRef.current.scrollIntoView({ block: "center", behavior: "smooth" });
    }
  }, [activeFileKey, activeHighlightLoc]);

  const filteredJobs = useMemo(() => {
    if (!report) return [];
    const q = jobFilter.trim().toLowerCase();
    return report.jobs.filter((j) => {
      if (!showHidden && j.isHidden) return false;
      if (!q) return true;
      return j.jobName.toLowerCase().includes(q) || (j.stage ?? "").toLowerCase().includes(q);
    });
  }, [report, jobFilter, showHidden]);

  const selectedJob = useMemo(() => {
    if (!report || !selectedJobName) return null;
    return report.jobs.find((j) => j.jobName === selectedJobName) ?? null;
  }, [report, selectedJobName]);

  const activeFile = useMemo(() => {
    if (!report) return null;
    return report.files.find((f) => fileKey(f.path, f.project) === activeFileKey) ?? report.files[0] ?? null;
  }, [report, activeFileKey]);

  const highlightRange = useMemo(() => {
    const loc = activeHighlightLoc ?? selectedKey?.origin ?? selectedJob?.definedAt ?? null;
    if (!loc || !activeFile || fileKey(loc.file, loc.project) !== fileKey(activeFile.path, activeFile.project) || loc.startLine <= 0) {
      return null;
    }
    return { start: loc.startLine, end: Math.max(loc.endLine, loc.startLine) };
  }, [activeHighlightLoc, selectedKey, selectedJob, activeFile]);

  const focusLocation = (loc: SourceLocation) => {
    if (!loc.file || loc.kind === "external") return;
    setViewerMode("source");
    setActiveFileKey(fileKey(loc.file, loc.project));
    setActiveHighlightLoc(loc);
  };

  return (
    <div>
      <div className="card-header">
        <div>
          <h2 style={{ margin: 0 }}>
            Config Source Mapping — {project.path_with_namespace}{" "}
            <span className="mono">({ref}{sha ? ` @ ${sha.slice(0, 7)}` : ""})</span>
          </h2>
          <div className="muted">
            Authoritative merge via GitLab project-scoped CI Lint + local <span className="mono">yaml.v3</span> AST provenance.
          </div>
        </div>
        <div className="actions" style={{ marginTop: 0 }}>
          <div className="segmented" role="group" aria-label="Code viewer mode">
            <button
              type="button"
              className={`seg-btn ${viewerMode === "source" ? "active" : ""}`}
              onClick={() => setViewerMode("source")}
            >
              Source Files
            </button>
            <button
              type="button"
              className={`seg-btn ${viewerMode === "merged" ? "active" : ""}`}
              onClick={() => setViewerMode("merged")}
            >
              Merged YAML
            </button>
          </div>
          <button
            type="button"
            className="btn"
            disabled={loading}
            onClick={() => setRefreshTick((n) => n + 1)}
          >
            {loading ? "Analyzing…" : "Re-analyze Config"}
          </button>
        </div>
      </div>

      {error && <div className="banner error">{error}</div>}

      {loading && !report && (
        <div className="muted" style={{ padding: "1.5rem 0" }}>
          Fetching CI YAML files and computing AST source map…
        </div>
      )}

      {report && (
        <>
          <div className="badges" style={{ marginBottom: "0.75rem" }}>
            <span className={`badge ${report.valid ? "ok" : "danger"}`}>
              CI Lint: {report.valid ? "Valid" : "Invalid"}
            </span>
            <span className="badge">{report.files.length} files loaded</span>
            <span className="badge">{report.includes.length} includes</span>
            <span className="badge">{report.jobs.filter((j) => !j.isHidden).length} jobs</span>
            {report.fromCache && <span className="badge ok">From SQLite Cache</span>}
          </div>

          {report.errors.map((e) => (
            <div key={e} className="banner error">
              {e}
            </div>
          ))}
          {report.warnings.map((w) => (
            <div key={w} className="banner">
              {w}
            </div>
          ))}

          {report.includes.length > 0 && (
            <div className="includes-strip">
              {report.includes.map((inc, idx) => (
                <span
                  key={`${inc.type}-${inc.location}-${idx}`}
                  className={`badge ${inc.resolved ? "ok" : "warn"}`}
                  title={inc.error || `Declared in ${inc.fromFile}:L${inc.line}`}
                >
                  {inc.type}: {inc.location}
                  {!inc.resolved ? " (unresolved)" : ""}
                </span>
              ))}
            </div>
          )}

          <div className="sourcemap-grid">
            <div className="sourcemap-left">
              <div style={{ display: "flex", gap: "0.5rem", alignItems: "center", marginBottom: "0.6rem" }}>
                <input
                  className="input"
                  type="search"
                  placeholder="Filter jobs…"
                  value={jobFilter}
                  onChange={(e) => setJobFilter(e.target.value)}
                />
                <label className="muted" style={{ whiteSpace: "nowrap", display: "flex", gap: "0.3rem", alignItems: "center" }}>
                  <input
                    type="checkbox"
                    checked={showHidden}
                    onChange={(e) => setShowHidden(e.target.checked)}
                  />
                  .hidden
                </label>
              </div>

              <div className="list" style={{ maxHeight: "200px" }}>
                {filteredJobs.map((job) => (
                  <button
                    key={job.jobName}
                    type="button"
                    className={`list-item ${selectedJobName === job.jobName ? "selected" : ""}`}
                    onClick={() => {
                      setSelectedJobName(job.jobName);
                      setSelectedKey(null);
                      focusLocation(job.definedAt);
                    }}
                  >
                    <div className="list-item-title">
                      {job.jobName}{" "}
                      {job.stage && <span className="muted">({job.stage})</span>}
                    </div>
                    <div className="list-item-sub mono">{formatLoc(job.definedAt)}</div>
                  </button>
                ))}
              </div>

              {selectedJob && (
                <div style={{ marginTop: "0.9rem" }}>
                  <div className="muted" style={{ marginBottom: "0.4rem" }}>
                    Resolved keys for <strong>{selectedJob.jobName}</strong>
                    {selectedJob.extends && selectedJob.extends.length > 0 && (
                      <> · extends: <span className="mono">{selectedJob.extends.join(", ")}</span></>
                    )}
                  </div>
                  <table>
                    <thead>
                      <tr>
                        <th>Key</th>
                        <th>Origin</th>
                        <th>How</th>
                      </tr>
                    </thead>
                    <tbody>
                      {selectedJob.keys.map((kp) => (
                        <tr
                          key={kp.key}
                          className={`selectable ${selectedKey?.key === kp.key ? "selected" : ""}`}
                          onClick={() => {
                            setSelectedKey(kp);
                            focusLocation(kp.origin);
                          }}
                        >
                          <td className="mono">{kp.key}</td>
                          <td className="mono" style={{ fontSize: "0.75rem" }}>
                            {formatLoc(kp.origin)}
                            {kp.origin.detail && (
                              <div className="list-item-sub">{kp.origin.detail}</div>
                            )}
                          </td>
                          <td>
                            <span className={`badge ${kindBadgeClass(kp.origin.kind)}`}>
                              {kp.origin.kind}
                            </span>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>

                  {selectedKey?.chain && selectedKey.chain.length > 0 && (
                    <div style={{ marginTop: "0.75rem" }}>
                      <div className="muted" style={{ marginBottom: "0.35rem" }}>
                        Resolution Chain for <span className="mono">{selectedKey.key}</span>
                      </div>
                      <div className="badges">
                        <button
                          type="button"
                          className={`badge ${kindBadgeClass(selectedKey.origin.kind)} mono`}
                          style={{ cursor: "pointer" }}
                          onClick={() => focusLocation(selectedKey.origin)}
                          title={selectedKey.origin.detail || "Jump to origin"}
                        >
                          {formatLoc(selectedKey.origin)} ({selectedKey.origin.kind})
                        </button>
                        {selectedKey.chain.map((hop, idx) => (
                          <button
                            key={`${hop.project ?? ""}:${hop.file}:${hop.startLine}:${idx}`}
                            type="button"
                            className="badge mono"
                            style={{ cursor: hop.kind === "external" ? "default" : "pointer" }}
                            onClick={() => focusLocation(hop)}
                            title={hop.detail || "Jump to resolution hop"}
                          >
                            {hop.detail ? `${hop.detail} → ` : ""}
                            {formatLoc(hop)}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>

            <div className="sourcemap-right">
              {viewerMode === "source" ? (
                <>
                  <div className="file-tabs">
                    {report.files.map((f) => {
                      const key = fileKey(f.path, f.project);
                      const label = f.project ? `${f.project}:${f.path}` : f.path;
                      return (
                        <button
                          key={key}
                          type="button"
                          className={`file-tab ${activeFile && fileKey(activeFile.path, activeFile.project) === key ? "active" : ""}`}
                          onClick={() => setActiveFileKey(key)}
                        >
                          {label}
                        </button>
                      );
                    })}
                  </div>
                  {activeFile && (
                    <div className="code-viewer mono">
                      {activeFile.content.split("\n").map((line, i) => {
                        const lineNo = i + 1;
                        const active =
                          highlightRange !== null &&
                          lineNo >= highlightRange.start &&
                          lineNo <= highlightRange.end;
                        const isAnchor = highlightRange !== null && lineNo === highlightRange.start;
                        return (
                          <div
                            key={lineNo}
                            ref={isAnchor ? highlightRef : null}
                            className={`code-line ${active ? "active" : ""}`}
                          >
                            <span className="line-no">{lineNo}</span>
                            <span className="line-text">{line || " "}</span>
                          </div>
                        );
                      })}
                    </div>
                  )}
                </>
              ) : (
                <div className="code-viewer mono">
                  {(report.mergedYAML || "# No merged YAML returned").split("\n").map((line, i) => (
                    <div key={i + 1} className="code-line">
                      <span className="line-no">{i + 1}</span>
                      <span className="line-text">{line || " "}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>
        </>
      )}
    </div>
  );
}
