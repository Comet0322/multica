import { vi, it, expect, beforeEach, afterEach, describe } from "vitest";
import {
  render,
  screen,
  fireEvent,
  waitFor,
  cleanup,
  within,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import type { AgentRuntime } from "@multica/core/types";
import enCommon from "../../locales/en/common.json";
import enLayout from "../../locales/en/layout.json";
import enRuntimes from "../../locales/en/runtimes.json";
import {
  isOMALocator,
  OMADetailPage,
  omaStatus,
  omaViewFromRuntime,
} from "./oma-detail-page";

const FIXTURE_VALUE_1 = "k-secret";

const { ApiError, mocks, nav } = vi.hoisted(() => {
  class ApiError extends Error {
    status: number;
    body: unknown;
    constructor(message: string, status: number, body: unknown) {
      super(message);
      this.status = status;
      this.body = body;
    }
  }
  return {
    ApiError,
    mocks: {
      getOMAConnection: vi.fn(),
      listMembers: vi.fn(),
      listRuntimes: vi.fn(),
      listAgents: vi.fn(),
      stopOMAConnection: vi.fn(),
      saveOMAConnection: vi.fn(),
      resumeOMAConnection: vi.fn(),
      disconnectOMAConnection: vi.fn(),
      checkOMAConnection: vi.fn(),
    },
    nav: { push: vi.fn(), replace: vi.fn() },
  };
});
vi.mock("@multica/core/api", () => ({ api: mocks, ApiError }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-test" }));
vi.mock("@multica/core/auth", () => {
  const state = { user: { id: "owner" } };
  return {
    useAuthStore: Object.assign(
      (selector: (s: typeof state) => unknown) => selector(state),
      { getState: () => state },
    ),
  };
});
vi.mock("@multica/core/agents", () => ({
  useWorkspacePresenceMap: () => ({ byAgent: new Map() }),
}));
vi.mock("@multica/core/paths", () => ({
  useWorkspacePaths: () => ({
    runtimes: () => "/acme/runtimes",
    newAgentManual: () => "/acme/agents/new/manual",
    agentDetail: (id: string) => `/acme/agents/${id}`,
  }),
}));
vi.mock("../../navigation", () => ({
  useNavigation: () => nav,
  AppLink: ({ href, children }: { href: string; children: React.ReactNode }) => (
    <a href={href}>{children}</a>
  ),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("./usage-section", () => ({ UsageSection: () => null }));
vi.mock("./runtime-detail", () => ({
  ServingAgentList: ({ agents }: { agents: { id: string; name: string }[] }) => (
    <ul aria-label="serving agents">
      {agents.map((agent) => (
        <li key={agent.id}>{agent.name}</li>
      ))}
    </ul>
  ),
}));

const connection = {
  available: true,
  configured: true,
  name: "OMA",
  baseUrl: "http://oma.test/v1",
  environmentId: "env_one",
  gitGatewayUrl: "http://git.test",
  hasApiKey: true,
  maxConcurrency: 3,
  enabled: true,
  status: "online",
  lastError: "",
  runtimeId: "rt_oma",
  activeRuns: 1,
  queuedRuns: 0,
};

const unconfigured = {
  ...connection,
  configured: false,
  hasApiKey: false,
  name: "",
  baseUrl: "",
  environmentId: "",
  gitGatewayUrl: "",
  runtimeId: "",
};

beforeEach(() => {
  mocks.getOMAConnection.mockResolvedValue(connection);
  mocks.listMembers.mockResolvedValue([{ user_id: "owner", role: "owner" }]);
  mocks.listRuntimes.mockResolvedValue([
    {
      id: "rt_oma",
      provider: "open_managed_agents",
      status: "online",
      visibility: "public",
    },
  ]);
  mocks.listAgents.mockResolvedValue([
    { id: "a1", name: "Reviewer", runtime_id: "rt_oma", archived_at: null },
    { id: "a2", name: "Local helper", runtime_id: "rt_local", archived_at: null },
  ]);
  mocks.checkOMAConnection.mockResolvedValue(undefined);
  mocks.saveOMAConnection.mockResolvedValue(connection);
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function mount() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <I18nProvider
      locale="en"
      resources={{ en: { common: enCommon, layout: enLayout, runtimes: enRuntimes } }}
    >
      <QueryClientProvider client={client}>
        <OMADetailPage />
      </QueryClientProvider>
    </I18nProvider>,
  );
  return client;
}

describe("isOMALocator", () => {
  const runtimes = [
    { id: "rt_oma", provider: "open_managed_agents" },
    { id: "rt_local", provider: "claude" },
  ] as AgentRuntime[];
  it("accepts the page locator, the managed machine id and an OMA runtime id", () => {
    expect(isOMALocator("open-managed-agents", runtimes)).toBe(true);
    expect(isOMALocator("cloud:oma-managed-ws-test", runtimes)).toBe(true);
    expect(isOMALocator("rt_oma", runtimes)).toBe(true);
    expect(isOMALocator("rt_local", runtimes)).toBe(false);
    expect(isOMALocator("cloud:qoder-managed-ws-test", runtimes)).toBe(false);
  });
});

describe("omaStatus", () => {
  it("reads a stopped connection as paused whatever its last status was", () => {
    expect(omaStatus({ enabled: false, status: "online" })).toBe("stopped");
    expect(omaStatus({ enabled: true, status: "online" })).toBe("online");
    expect(omaStatus({ enabled: true, status: "error" })).toBe("error");
    expect(omaStatus({ enabled: true, status: "offline" })).toBe("offline");
    expect(omaStatus({ enabled: true, status: "" })).toBe("starting");
  });
  it("shows a member only the runtime's own state", () => {
    const view = omaViewFromRuntime({
      id: "rt_oma",
      status: "offline",
    } as AgentRuntime);
    expect(view).toMatchObject({ configured: true, status: "offline", runtimeId: "rt_oma" });
  });
});

it("shows the saved connection with its agents", async () => {
  const client = mount();
  expect(
    await screen.findByRole("heading", { name: "Open Managed Agents" }),
  ).toBeInTheDocument();
  expect(await screen.findByText("http://oma.test/v1")).toBeInTheDocument();
  expect(screen.getByText("env_one")).toBeInTheDocument();
  expect(screen.getByText("http://git.test")).toBeInTheDocument();
  const serving = await screen.findByRole("list", { name: "serving agents" });
  expect(within(serving).getByText("Reviewer")).toBeInTheDocument();
  expect(within(serving).queryByText("Local helper")).not.toBeInTheDocument();
  expect(screen.getByText("1 of 3 running · 0 queued")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Create an agent with it" }));
  expect(nav.push).toHaveBeenCalledWith("/acme/agents/new/manual?runtime=rt_oma");
  client.clear();
});

it("connects through the form while nothing is saved", async () => {
  mocks.getOMAConnection.mockResolvedValue(unconfigured);
  mocks.saveOMAConnection.mockResolvedValue(connection);
  const client = mount();
  const connect = await screen.findByRole("button", { name: "Connect" });
  expect(connect).toBeDisabled();

  fireEvent.change(screen.getByLabelText("Server URL"), {
    target: { value: " http://oma.test/v1 " },
  });
  fireEvent.change(screen.getByLabelText("API key"), {
    target: { value: FIXTURE_VALUE_1 },
  });
  fireEvent.change(screen.getByLabelText("Environment ID"), {
    target: { value: "env_one" },
  });
  expect(connect).toBeEnabled();
  fireEvent.click(connect);

  await waitFor(() => expect(mocks.saveOMAConnection).toHaveBeenCalledTimes(1));
  expect(mocks.saveOMAConnection).toHaveBeenCalledWith("ws-test", {
    name: "Open Managed Agents",
    baseUrl: "http://oma.test/v1",
    apiKey: FIXTURE_VALUE_1,
    environmentId: "env_one",
    gitGatewayUrl: "",
    maxConcurrency: 3,
  });
  client.clear();
});

it("tests the typed connection without saving it and shows a refusal", async () => {
  mocks.getOMAConnection.mockResolvedValue(unconfigured);
  mocks.checkOMAConnection.mockRejectedValueOnce(
    new ApiError("OMA API returned HTTP 404", 400, null),
  );
  const client = mount();
  await screen.findByRole("button", { name: "Connect" });
  fireEvent.change(screen.getByLabelText("Server URL"), {
    target: { value: "http://oma.test/v1" },
  });
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "k" } });
  fireEvent.change(screen.getByLabelText("Environment ID"), {
    target: { value: "env_missing" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test connection" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("OMA API returned HTTP 404");
  expect(mocks.checkOMAConnection).toHaveBeenCalledTimes(1);
  expect(mocks.saveOMAConnection).not.toHaveBeenCalled();

  mocks.checkOMAConnection.mockResolvedValueOnce(undefined);
  fireEvent.change(screen.getByLabelText("Environment ID"), {
    target: { value: "env_one" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test connection" }));
  expect(await screen.findByText("Connection successful")).toBeInTheDocument();
  client.clear();
});

it("tests the saved connection without sending its key", async () => {
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Test connection" }));
  await waitFor(() => expect(mocks.checkOMAConnection).toHaveBeenCalledTimes(1));
  expect(mocks.checkOMAConnection.mock.calls[0]![1]).toMatchObject({
    baseUrl: "http://oma.test/v1",
    environmentId: "env_one",
    apiKey: "",
  });
  client.clear();
});

it("edits the connection and keeps the saved key when the field is blank", async () => {
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
  const dialog = await screen.findByRole("dialog");
  const key = within(dialog).getByLabelText("API key");
  expect(key).toHaveAttribute("placeholder", "Leave blank to keep the saved key");
  fireEvent.change(within(dialog).getByLabelText("Concurrent runs"), {
    target: { value: "5" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
  await waitFor(() => expect(mocks.saveOMAConnection).toHaveBeenCalledTimes(1));
  expect(mocks.saveOMAConnection.mock.calls[0]![1]).toMatchObject({
    name: "OMA",
    apiKey: "",
    maxConcurrency: 5,
    environmentId: "env_one",
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  client.clear();
});

it("keeps the edit dialog open and shows why a save was refused", async () => {
  mocks.saveOMAConnection.mockRejectedValueOnce(
    new ApiError(
      "wait for active Open Managed Agents tasks to finish before changing configuration",
      409,
      null,
    ),
  );
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
  expect(await within(dialog).findByRole("alert")).toHaveTextContent(
    "wait for active Open Managed Agents tasks",
  );
  expect(screen.getByRole("dialog")).toBeInTheDocument();
  client.clear();
});

it("asks before pausing and names the agents it strands", async () => {
  mocks.stopOMAConnection.mockResolvedValue({ ...connection, enabled: false });
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Pause" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).getByText("Pause Open Managed Agents?")).toBeInTheDocument();
  expect(within(dialog).getByText("Reviewer")).toBeInTheDocument();
  expect(mocks.stopOMAConnection).not.toHaveBeenCalled();
  fireEvent.click(within(dialog).getByRole("button", { name: "Pause" }));
  await waitFor(() => expect(mocks.stopOMAConnection).toHaveBeenCalledWith("ws-test"));
  client.clear();
});

it("resumes a paused connection without sending settings", async () => {
  mocks.getOMAConnection.mockResolvedValue({
    ...connection,
    enabled: false,
    status: "stopped",
  });
  mocks.resumeOMAConnection.mockResolvedValue(connection);
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Resume" }));
  await waitFor(() => expect(mocks.resumeOMAConnection).toHaveBeenCalledWith("ws-test"));
  expect(mocks.saveOMAConnection).not.toHaveBeenCalled();
  client.clear();
});

it("disconnects after confirming the latest agents to unbind", async () => {
  mocks.disconnectOMAConnection
    .mockRejectedValueOnce(
      new ApiError("plan changed", 409, {
        code: "runtime_delete_plan_changed",
        active_agents: [
          { id: "a1", name: "Reviewer" },
          { id: "a3", name: "Triage" },
        ],
      }),
    )
    .mockResolvedValueOnce({ ...connection, configured: false });
  const client = mount();
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).getByText("Reviewer")).toBeInTheDocument();

  fireEvent.click(within(dialog).getByRole("button", { name: "Disconnect" }));
  expect(
    await within(dialog).findByText(
      "The agents on Open Managed Agents changed. Review the list and confirm again.",
    ),
  ).toBeInTheDocument();
  expect(within(dialog).getByText("Triage")).toBeInTheDocument();
  expect(mocks.disconnectOMAConnection).toHaveBeenLastCalledWith("ws-test", ["a1"]);
  expect(nav.replace).not.toHaveBeenCalled();

  fireEvent.click(within(dialog).getByRole("button", { name: "Disconnect" }));
  await waitFor(() =>
    expect(mocks.disconnectOMAConnection).toHaveBeenLastCalledWith("ws-test", [
      "a1",
      "a3",
    ]),
  );
  await waitFor(() => expect(nav.replace).toHaveBeenCalledWith("/acme/runtimes"));
  client.clear();
});

it("never reads the admin-only connection for a member", async () => {
  mocks.listMembers.mockResolvedValue([{ user_id: "owner", role: "member" }]);
  const client = mount();
  const serving = await screen.findByRole("list", { name: "serving agents" });
  expect(within(serving).getByText("Reviewer")).toBeInTheDocument();
  expect(mocks.getOMAConnection).not.toHaveBeenCalled();
  expect(screen.getByText("Online")).toBeInTheDocument();
  for (const name of ["Disconnect", "Pause", "Edit", "Test connection", "Connect"]) {
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
  }
  client.clear();
});

it("tells a member nothing is connected when no runtime exists", async () => {
  mocks.listMembers.mockResolvedValue([{ user_id: "owner", role: "member" }]);
  mocks.listRuntimes.mockResolvedValue([]);
  const client = mount();
  expect(
    await screen.findByText("Open Managed Agents isn't connected"),
  ).toBeInTheDocument();
  expect(mocks.getOMAConnection).not.toHaveBeenCalled();
  client.clear();
});

it("explains a server that cannot hold the connection secret", async () => {
  mocks.getOMAConnection.mockResolvedValue({ ...unconfigured, available: false });
  const client = mount();
  expect(
    await screen.findByText("Server setup is required: configure MULTICA_VCS_SECRET_KEY."),
  ).toBeInTheDocument();
  client.clear();
});
