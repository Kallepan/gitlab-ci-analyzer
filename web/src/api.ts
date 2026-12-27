export interface Capabilities {
  version: string;
  persistenceMode: "sqlite" | "memory";
  gitlabConfigured: boolean;
  gitlabURL: string;
  authSource?: string;
  tlsInsecure: boolean;
  hasMasterKey: boolean;
  zeroTelemetry: boolean;
  airGapSafe: boolean;
}

export interface ConnectionProbe {
  gitlabURL: string;
  version: string;
  revision?: string;
  username?: string;
  name?: string;
  tokenName?: string;
  scopes?: string[];
  expiresAt?: string;
  hasReadAPI: boolean;
  warnings: string[];
}

export interface AuthStatus {
  connected: boolean;
  source?: string;
  gitlabURL?: string;
  probe?: ConnectionProbe;
}

export interface SavedProfile {
  id: string;
  name: string;
  gitlabURL: string;
  createdAt: number;
  updatedAt: number;
}

export interface Project {
  id: number;
  name: string;
  name_with_namespace: string;
  path_with_namespace: string;
  default_branch: string;
  web_url: string;
  last_activity_at: string;
}

export interface Pipeline {
  id: number;
  iid: number;
  project_id: number;
  sha: string;
  ref: string;
  status: string;
  source: string;
  created_at: string;
  updated_at: string;
  web_url: string;
}

export interface SectionTiming {
  name: string;
  category: string;
  startTS: number;
  endTS: number;
  durationSeconds: number;
  depth: number;
  unclosed?: boolean;
}

export interface PhaseSummary {
  category: string;
  label: string;
  durationSeconds: number;
}

export interface JobBreakdown {
  jobID: number;
  name: string;
  stage: string;
  status: string;
  runnerName?: string;
  webURL?: string;
  failureReason?: string;
  allowFailure: boolean;
  createdAt?: string;
  startedAt?: string;
  finishedAt?: string;
  offsetSeconds: number;
  queueSeconds: number;
  durationSeconds: number;
  totalSeconds: number;
  unattributedSeconds: number;
  traceAvailable: boolean;
  hasSections: boolean;
  fromCache: boolean;
  traceNote?: string;
  phases: PhaseSummary[];
  sections: SectionTiming[];
}

export interface PipelineSummary {
  totalJobs: number;
  analyzedJobs: number;
  cachedJobs: number;
  fetchedJobs: number;
  traceUnavailableJobs: number;
  wallClockSeconds: number;
  totalRunnerSeconds: number;
  totalQueueSeconds: number;
  totalScriptSeconds: number;
  totalOverheadSeconds: number;
  phaseTotals: PhaseSummary[];
}

export interface PipelineXRay {
  projectID: number;
  pipelineID: number;
  parserVersion: number;
  summary: PipelineSummary;
  stages: string[];
  jobs: JobBreakdown[];
}

export interface SourceLocation {
  file: string;
  project?: string;
  startLine: number;
  endLine: number;
  column?: number;
  kind: "direct" | "included" | "extended" | "anchor" | "referenced" | "overridden" | "external";
  confidence: "exact" | "inferred" | "unresolved";
  detail?: string;
}

export interface IncludeNode {
  type: string;
  location: string;
  project?: string;
  ref?: string;
  file?: string;
  inputs?: Record<string, string>;
  resolved: boolean;
  error?: string;
  fromFile: string;
  line: number;
}

export interface KeyProvenance {
  key: string;
  origin: SourceLocation;
  chain?: SourceLocation[];
  valuePreview?: string;
}

export interface JobSourceMap {
  jobName: string;
  stage?: string;
  isHidden: boolean;
  definedAt: SourceLocation;
  extends?: string[];
  keys: KeyProvenance[];
}

export interface RawFileView {
  path: string;
  project?: string;
  ref?: string;
  lineCount: number;
  content: string;
}

export interface SourceMapReport {
  projectID: number;
  ref: string;
  commitSHA: string;
  entryFile: string;
  valid: boolean;
  errors: string[];
  warnings: string[];
  mergedYAML: string;
  fromCache: boolean;
  includes: IncludeNode[];
  files: RawFileView[];
  jobs: JobSourceMap[];
  globalKeys: KeyProvenance[];
}

export interface OptimizationLocation {
  file: string;
  startLine: number;
  endLine: number;
  jobName?: string;
  key?: string;
}

export interface OptimizationFinding {
  id: string;
  ruleID: string;
  title: string;
  category: "DRY" | "DAG" | "Performance" | "Maintainability";
  severity: "high" | "medium" | "low";
  confidence: string;
  summary: string;
  recommendation: string;
  caveat?: string;
  locations: OptimizationLocation[];
  suggestedYAML?: string;
  estimatedLinesSaved?: number;
  estimatedSecondsSaved?: number;
}

export interface OptimizationSummary {
  totalFindings: number;
  highCount: number;
  mediumCount: number;
  lowCount: number;
  byCategory: Record<string, number>;
  estimatedLinesSaved: number;
  estimatedSecondsSaved: number;
}

export interface OptimizationReport {
  projectID: number;
  ref: string;
  commitSHA: string;
  pipelineID?: number;
  deterministicOnly: boolean;
  advisorEnabled: boolean;
  summary: OptimizationSummary;
  findings: OptimizationFinding[];
}

async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? "GET").toUpperCase();
  const headers = new Headers(init?.headers);
  if (method !== "GET" && method !== "HEAD") {
    headers.set("X-Requested-With", "fetch");
    if (init?.body && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json");
    }
  }
  const res = await fetch(path, { ...init, method, headers, credentials: "same-origin" });
  const data = (await res.json().catch(() => ({}))) as { error?: string } & T;
  if (!res.ok) {
    throw new Error(data.error ?? `Request failed (HTTP ${res.status})`);
  }
  return data;
}

export const api = {
  capabilities: (signal?: AbortSignal) => requestJSON<Capabilities>("/api/v1/capabilities", { signal }),
  authStatus: (verify = false) =>
    requestJSON<AuthStatus>(`/api/v1/auth/status${verify ? "?verify=true" : ""}`),
  connect: (payload: {
    gitlabURL: string;
    token: string;
    persistEncrypted: boolean;
    profileName?: string;
    passphrase?: string;
  }) =>
    requestJSON<AuthStatus & { savedProfile?: SavedProfile }>("/api/v1/auth/connect", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  disconnect: () => requestJSON<{ connected: boolean }>("/api/v1/auth/disconnect", { method: "POST" }),
  listProfiles: () => requestJSON<{ profiles: SavedProfile[] }>("/api/v1/auth/profiles"),
  unlockProfile: (id: string, passphrase: string) =>
    requestJSON<AuthStatus>(`/api/v1/auth/profiles/${encodeURIComponent(id)}/unlock`, {
      method: "POST",
      body: JSON.stringify({ passphrase }),
    }),
  deleteProfile: (id: string) =>
    requestJSON<{ deleted: boolean }>(`/api/v1/auth/profiles/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  listProjects: (search = "") => {
    const qs = search.trim() ? `?search=${encodeURIComponent(search.trim())}` : "";
    return requestJSON<{ projects: Project[] }>(`/api/v1/projects${qs}`);
  },
  listPipelines: (projectId: number, ref = "") => {
    const qs = ref.trim() ? `?ref=${encodeURIComponent(ref.trim())}` : "";
    return requestJSON<{ pipelines: Pipeline[] }>(`/api/v1/projects/${projectId}/pipelines${qs}`);
  },
  pipelineXRay: (projectId: number, pipelineId: number, refresh = false, signal?: AbortSignal) => {
    const qs = refresh ? "?refresh=true" : "";
    return requestJSON<PipelineXRay>(
      `/api/v1/projects/${projectId}/pipelines/${pipelineId}/xray${qs}`,
      { signal }
    );
  },
  sourceMap: (
    projectId: number,
    ref: string,
    sha: string,
    refresh = false,
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams();
    if (ref) params.set("ref", ref);
    if (sha) params.set("sha", sha);
    if (refresh) params.set("refresh", "true");
    const qs = params.toString() ? `?${params.toString()}` : "";
    return requestJSON<SourceMapReport>(`/api/v1/projects/${projectId}/sourcemap${qs}`, { signal });
  },
  optimize: (
    projectId: number,
    ref: string,
    sha: string,
    pipelineId?: number,
    refresh = false,
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams();
    if (ref) params.set("ref", ref);
    if (sha) params.set("sha", sha);
    if (pipelineId && pipelineId > 0) params.set("pipeline_id", String(pipelineId));
    if (refresh) params.set("refresh", "true");
    const qs = params.toString() ? `?${params.toString()}` : "";
    return requestJSON<OptimizationReport>(`/api/v1/projects/${projectId}/optimize${qs}`, { signal });
  },
};
