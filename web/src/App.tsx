import { FormEvent, useCallback, useEffect, useMemo, useState } from "react";
import {
  api,
  AuthStatus,
  Capabilities,
  Pipeline,
  Project,
  SavedProfile,
} from "./api";
import PipelineXRayView from "./components/PipelineXRay";
import ConfigSourceMapView from "./components/ConfigSourceMap";
import OptimizationEngineView from "./components/OptimizationEngine";

type TabId = "xray" | "source-map" | "optimize";

const TABS: { id: TabId; label: string; title: string; description: string; adr: string }[] = [
  {
    id: "xray",
    label: "Pipeline X-Ray",
    title: "Pipeline X-Ray",
    description:
      "Inspect per-job durations (queueing, image pull, cache/artifact restore, script execution) parsed on demand via streaming ANSI section timestamps.",
    adr: "ADR-0005",
  },
  {
    id: "source-map",
    label: "Config Source Mapping",
    title: "Config Source Mapping",
    description:
      "Resolve merged .gitlab-ci.yml via GitLab's project-scoped CI Lint API (GitLab.com & self-hosted 19.x) and trace every key back to its origin file and line.",
    adr: "ADR-0004",
  },
  {
    id: "optimize",
    label: "DRY & Optimization Engine",
    title: "DRY & Optimization Engine",
    description:
      "Deterministic local YAML AST analysis for duplicated script/rules/variables blocks and critical-path needs: DAG improvements.",
    adr: "ADR-0006",
  },
];

function statusClass(status: string): string {
  if (status === "success") return "ok";
  if (status === "failed" || status === "canceled") return "danger";
  return "warn";
}

export default function App() {
  const [activeTab, setActiveTab] = useState<TabId>("xray");
  const [caps, setCaps] = useState<Capabilities | null>(null);
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [profiles, setProfiles] = useState<SavedProfile[]>([]);
  const [error, setError] = useState<string | null>(null);

  // Connection form state (token is never persisted in browser storage).
  const [gitlabURL, setGitlabURL] = useState("https://gitlab.com");
  const [token, setToken] = useState("");
  const [persistEncrypted, setPersistEncrypted] = useState(false);
  const [profileName, setProfileName] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [unlockPassphrases, setUnlockPassphrases] = useState<Record<string, string>>({});
  const [connecting, setConnecting] = useState(false);

  // Project & pipeline explorer state.
  const [projectSearch, setProjectSearch] = useState("");
  const [projects, setProjects] = useState<Project[]>([]);
  const [loadingProjects, setLoadingProjects] = useState(false);
  const [selectedProject, setSelectedProject] = useState<Project | null>(null);
  const [pipelines, setPipelines] = useState<Pipeline[]>([]);
  const [loadingPipelines, setLoadingPipelines] = useState(false);
  const [selectedPipeline, setSelectedPipeline] = useState<Pipeline | null>(null);

  const loadBootstrap = useCallback(async () => {
    try {
      const [c, a, p] = await Promise.all([
        api.capabilities(),
        api.authStatus(false),
        api.listProfiles(),
      ]);
      setCaps(c);
      setAuth(a);
      setProfiles(p.profiles);
      if (c.gitlabURL) {
        setGitlabURL(c.gitlabURL);
      }
      setError(null);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Failed to initialize dashboard");
    }
  }, []);

  useEffect(() => {
    void loadBootstrap();
  }, [loadBootstrap]);

  const fetchProjects = useCallback(async (search = "") => {
    setLoadingProjects(true);
    try {
      const res = await api.listProjects(search);
      setProjects(res.projects ?? []);
      setError(null);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Failed to list projects");
    } finally {
      setLoadingProjects(false);
    }
  }, []);

  // Client-side filter ensures immediate feedback and removes non-matching
  // entries even when running against stateless mock servers like Prism.
  const visibleProjects = useMemo(() => {
    const q = projectSearch.trim().toLowerCase();
    if (!q) return projects;
    return projects.filter((p) => {
      const haystack = [
        p.name,
        p.name_with_namespace,
        p.path_with_namespace,
        String(p.id),
      ]
        .join(" ")
        .toLowerCase();
      return haystack.includes(q);
    });
  }, [projects, projectSearch]);

  useEffect(() => {
    if (selectedProject && !visibleProjects.some((p) => p.id === selectedProject.id)) {
      setSelectedProject(null);
      setPipelines([]);
      setSelectedPipeline(null);
    }
  }, [visibleProjects, selectedProject]);

  useEffect(() => {
    if (auth?.connected) {
      void fetchProjects("");
    } else {
      setProjects([]);
      setSelectedProject(null);
      setPipelines([]);
      setSelectedPipeline(null);
    }
  }, [auth?.connected, fetchProjects]);

  const selectProject = async (project: Project) => {
    setSelectedProject(project);
    setSelectedPipeline(null);
    setLoadingPipelines(true);
    try {
      const res = await api.listPipelines(project.id);
      setPipelines(res.pipelines ?? []);
      setError(null);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Failed to list pipelines");
    } finally {
      setLoadingPipelines(false);
    }
  };

  const handleConnect = async (e: FormEvent) => {
    e.preventDefault();
    setConnecting(true);
    setError(null);
    try {
      const res = await api.connect({
        gitlabURL,
        token,
        persistEncrypted,
        profileName: profileName || undefined,
        passphrase: passphrase || undefined,
      });
      setToken("");
      setPassphrase("");
      setAuth(res);
      await loadBootstrap();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Connection failed");
    } finally {
      setConnecting(false);
    }
  };

  const handleDisconnect = async () => {
    setError(null);
    try {
      await api.disconnect();
      await loadBootstrap();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Disconnect failed");
    }
  };

  const handleVerify = async () => {
    setError(null);
    try {
      const res = await api.authStatus(true);
      setAuth(res);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Verification failed");
    }
  };

  const handleUnlock = async (id: string) => {
    setError(null);
    try {
      const res = await api.unlockProfile(id, unlockPassphrases[id] ?? "");
      setUnlockPassphrases((prev) => ({ ...prev, [id]: "" }));
      setAuth(res);
      await loadBootstrap();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Failed to unlock profile");
    }
  };

  const handleDeleteProfile = async (id: string) => {
    setError(null);
    try {
      await api.deleteProfile(id);
      const res = await api.listProfiles();
      setProfiles(res.profiles);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : "Failed to delete profile");
    }
  };

  const currentTab = TABS.find((t) => t.id === activeTab) ?? TABS[0];

  return (
    <main className="app">
      <header className="header">
        <div>
          <h1 className="title">GitLab CI Analyzer</h1>
          <p className="subtitle">Local, air-gap safe pipeline debugging and optimization dashboard</p>
        </div>
        <div className="badges">
          {caps?.zeroTelemetry && <span className="badge ok">Zero Telemetry</span>}
          {caps?.airGapSafe && <span className="badge ok">Air-Gap Safe</span>}
          <span className={`badge ${auth?.connected ? "ok" : "warn"}`}>
            {auth?.connected ? `Connected (${auth.source ?? "session"})` : "Disconnected"}
          </span>
          {caps && (
            <span className="badge">
              Storage: {caps.persistenceMode === "sqlite" ? "SQLite (/data)" : "In-Memory"}
            </span>
          )}
        </div>
      </header>

      {caps?.tlsInsecure && (
        <div className="banner">
          Warning: <strong>GITLAB_TLS_INSECURE</strong> is enabled. TLS certificate verification is bypassed — use only for temporary lab testing.
        </div>
      )}

      {error && <div className="banner error">{error}</div>}

      <section className="card" aria-label="GitLab Connection">
        <div className="card-header">
          <div>
            <h2>GitLab Connection</h2>
            <div className="muted">
              Tokens remain in backend memory by default (never browser storage). Requires{" "}
              <span className="mono">read_api</span> scope — <span className="mono">CI_JOB_TOKEN</span> is rejected by GitLab CI Lint.
            </div>
          </div>
          {auth?.connected && (
            <div className="actions" style={{ marginTop: 0 }}>
              <button type="button" className="btn" onClick={() => void handleVerify()}>
                Verify Token
              </button>
              <button type="button" className="btn danger" onClick={() => void handleDisconnect()}>
                Disconnect
              </button>
            </div>
          )}
        </div>

        {auth?.connected && auth.probe && (
          <div style={{ marginBottom: "0.75rem" }}>
            <div className="badges">
              <span className="badge ok">GitLab {auth.probe.version}</span>
              {auth.probe.username && <span className="badge">@{auth.probe.username}</span>}
              {auth.probe.scopes && auth.probe.scopes.length > 0 && (
                <span className="badge">Scopes: {auth.probe.scopes.join(", ")}</span>
              )}
            </div>
            {auth.probe.warnings.map((w) => (
              <div key={w} className="banner">
                {w}
              </div>
            ))}
          </div>
        )}

        {!auth?.connected && (
          <form onSubmit={(e) => void handleConnect(e)}>
            <div className="form-grid">
              <div className="field">
                <label htmlFor="gitlab-url">GitLab Base URL</label>
                <input
                  id="gitlab-url"
                  className="input"
                  type="url"
                  value={gitlabURL}
                  onChange={(e) => setGitlabURL(e.target.value)}
                  placeholder="https://gitlab.com or https://gitlab.corp.internal/gitlab"
                  required
                />
              </div>
              <div className="field">
                <label htmlFor="gitlab-token">Access Token (read_api)</label>
                <input
                  id="gitlab-token"
                  className="input"
                  type="password"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                  placeholder="glpat-..."
                  autoComplete="off"
                  required
                />
              </div>
            </div>

            <div className="checkbox-row">
              <input
                id="persist-encrypted"
                type="checkbox"
                checked={persistEncrypted}
                disabled={caps?.persistenceMode !== "sqlite"}
                onChange={(e) => setPersistEncrypted(e.target.checked)}
              />
              <label htmlFor="persist-encrypted">
                Save encrypted in local SQLite (AES-256-GCM + Argon2id)
                {caps?.persistenceMode !== "sqlite" && " — mount /data to enable"}
              </label>
            </div>

            {persistEncrypted && (
              <div className="form-grid" style={{ marginTop: "0.75rem" }}>
                <div className="field">
                  <label htmlFor="profile-name">Profile Label</label>
                  <input
                    id="profile-name"
                    className="input"
                    type="text"
                    value={profileName}
                    onChange={(e) => setProfileName(e.target.value)}
                    placeholder="Work GitLab"
                  />
                </div>
                <div className="field">
                  <label htmlFor="passphrase">
                    Unlock Passphrase {caps?.hasMasterKey ? "(optional — ANALYZER_MASTER_KEY set)" : "(required)"}
                  </label>
                  <input
                    id="passphrase"
                    className="input"
                    type="password"
                    value={passphrase}
                    onChange={(e) => setPassphrase(e.target.value)}
                    autoComplete="new-password"
                    required={!caps?.hasMasterKey}
                  />
                </div>
              </div>
            )}

            <div className="actions">
              <button type="submit" className="btn primary" disabled={connecting}>
                {connecting ? "Connecting…" : "Connect"}
              </button>
            </div>
          </form>
        )}

        {profiles.length > 0 && (
          <div className="profiles-list">
            <div className="muted">Saved Encrypted Profiles</div>
            {profiles.map((profile) => (
              <div key={profile.id} className="profile-row">
                <div>
                  <div className="list-item-title">{profile.name}</div>
                  <div className="list-item-sub">{profile.gitlabURL}</div>
                </div>
                <div className="actions" style={{ marginTop: 0 }}>
                  {!caps?.hasMasterKey && (
                    <input
                      type="password"
                      className="input"
                      style={{ width: "170px", padding: "0.38rem 0.6rem" }}
                      placeholder="Passphrase"
                      value={unlockPassphrases[profile.id] ?? ""}
                      onChange={(e) =>
                        setUnlockPassphrases((prev) => ({ ...prev, [profile.id]: e.target.value }))
                      }
                    />
                  )}
                  <button
                    type="button"
                    className="btn primary"
                    onClick={() => void handleUnlock(profile.id)}
                  >
                    Unlock
                  </button>
                  <button
                    type="button"
                    className="btn danger"
                    onClick={() => void handleDeleteProfile(profile.id)}
                  >
                    Delete
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      {auth?.connected && (
        <section className="card" aria-label="Projects and Pipelines">
          <div className="card-header">
            <h2>Projects &amp; Pipelines</h2>
            {selectedPipeline && (
              <span className="badge ok">
                Selected Pipeline #{selectedPipeline.iid} ({selectedPipeline.ref})
              </span>
            )}
          </div>
          <div className="explorer-grid">
            <div className="explorer-projects">
              <form
                style={{ display: "flex", gap: "0.45rem" }}
                onSubmit={(e) => {
                  e.preventDefault();
                  void fetchProjects(projectSearch);
                }}
              >
                <input
                  className="input"
                  type="search"
                  placeholder="Search projects…"
                  value={projectSearch}
                  onChange={(e) => {
                    const next = e.target.value;
                    setProjectSearch(next);
                    if (next === "" && projectSearch !== "") {
                      void fetchProjects("");
                    }
                  }}
                />
                {projectSearch && (
                  <button
                    type="button"
                    className="btn"
                    onClick={() => {
                      setProjectSearch("");
                      void fetchProjects("");
                    }}
                  >
                    Clear
                  </button>
                )}
                <button type="submit" className="btn" disabled={loadingProjects}>
                  Search
                </button>
              </form>
              <div className="explorer-projects-list-wrap">
                <div className="explorer-projects-list">
                  {loadingProjects && <div className="muted">Loading projects…</div>}
                  {!loadingProjects && visibleProjects.length === 0 && (
                    <div className="muted">No matching projects found.</div>
                  )}
                  {visibleProjects.map((p) => (
                    <button
                      key={p.id}
                      type="button"
                      className={`list-item ${selectedProject?.id === p.id ? "selected" : ""}`}
                      onClick={() => void selectProject(p)}
                    >
                      <div className="list-item-title" title={p.path_with_namespace}>
                        {p.path_with_namespace}
                      </div>
                      <div className="list-item-sub">
                        ID {p.id} · default branch: {p.default_branch || "main"}
                      </div>
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="explorer-pipelines">
              {!selectedProject ? (
                <div className="pipelines-scroll muted" style={{ padding: "0.9rem" }}>
                  Select a project to view its recent pipelines.
                </div>
              ) : (
                <>
                  <div className="muted">
                    Recent pipelines for <strong>{selectedProject.path_with_namespace}</strong>
                  </div>
                  <div className="pipelines-scroll">
                    {loadingPipelines ? (
                      <div className="muted" style={{ padding: "0.9rem" }}>
                        Loading pipelines…
                      </div>
                    ) : pipelines.length === 0 ? (
                      <div className="muted" style={{ padding: "0.9rem" }}>
                        No pipelines found for this project.
                      </div>
                    ) : (
                      <table>
                        <thead>
                          <tr>
                            <th>IID</th>
                            <th>Status</th>
                            <th>Ref</th>
                            <th>SHA</th>
                          </tr>
                        </thead>
                        <tbody>
                          {pipelines.map((pl) => (
                            <tr
                              key={pl.id}
                              className={`selectable ${selectedPipeline?.id === pl.id ? "selected" : ""}`}
                              onClick={() => setSelectedPipeline(pl)}
                            >
                              <td className="mono">#{pl.iid}</td>
                              <td>
                                <span className={`badge ${statusClass(pl.status)}`}>{pl.status}</span>
                              </td>
                              <td className="ref-cell" title={pl.ref}>
                                {pl.ref}
                              </td>
                              <td className="mono">{pl.sha.slice(0, 8)}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    )}
                  </div>
                </>
              )}
            </div>
          </div>
        </section>
      )}

      <nav className="tabs" aria-label="Primary sections">
        {TABS.map((tab) => (
          <button
            key={tab.id}
            type="button"
            className={`tab ${activeTab === tab.id ? "active" : ""}`}
            onClick={() => setActiveTab(tab.id)}
          >
            {tab.label}
          </button>
        ))}
      </nav>

      <section className="panel" aria-labelledby="panel-title">
        {activeTab === "xray" && selectedProject && selectedPipeline ? (
          <PipelineXRayView project={selectedProject} pipeline={selectedPipeline} />
        ) : activeTab === "source-map" && selectedProject ? (
          <ConfigSourceMapView project={selectedProject} pipeline={selectedPipeline} />
        ) : activeTab === "optimize" && selectedProject ? (
          <OptimizationEngineView project={selectedProject} pipeline={selectedPipeline} />
        ) : (
          <>
            <h2 id="panel-title">{currentTab.title}</h2>
            <p>{currentTab.description}</p>
            <p>
              {selectedProject && selectedPipeline ? (
                <>
                  Ready for <strong>{selectedProject.path_with_namespace}</strong> pipeline{" "}
                  <span className="mono">#{selectedPipeline.iid}</span>.
                </>
              ) : (
                <>Connect to GitLab and select a project and pipeline above to run {currentTab.title}.</>
              )}
            </p>
          </>
        )}
      </section>
    </main>
  );
}
