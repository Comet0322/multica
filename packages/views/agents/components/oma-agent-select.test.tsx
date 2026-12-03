import { vi, it, expect, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, cleanup } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import enRuntimes from "../../locales/en/runtimes.json";
import { OMAAgentSelect } from "./oma-agent-select";

const { mocks } = vi.hoisted(() => ({ mocks: { listOMAAgents: vi.fn() } }));
vi.mock("@multica/core/api", () => ({ api: mocks }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-test" }));

beforeEach(() => {
  mocks.listOMAAgents.mockResolvedValue([
    { id: "agent_pi", name: "Pi" },
    { id: "agent_claude", name: "Claude Code" },
  ]);
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function mount(value: string, onChange = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes } }}>
      <QueryClientProvider client={client}>
        <OMAAgentSelect value={value} onChange={onChange} />
      </QueryClientProvider>
    </I18nProvider>,
  );
  return { client, onChange };
}

it("lists the agents of the workspace's OMA and reports the pick", async () => {
  const { client, onChange } = mount("");
  const trigger = await screen.findByRole("combobox", { name: "OMA agent" });
  await waitFor(() => expect(trigger).toBeEnabled());
  expect(mocks.listOMAAgents).toHaveBeenCalledWith("ws-test");
  const user = userEvent.setup();
  await user.click(trigger);
  await user.click(await screen.findByRole("option", { name: "Claude Code" }));
  expect(onChange).toHaveBeenCalledWith("agent_claude");
  client.clear();
});

it("shows the bound agent by name", async () => {
  const { client } = mount("agent_pi");
  await waitFor(() =>
    expect(screen.getByRole("combobox", { name: "OMA agent" })).toHaveTextContent("Pi"),
  );
  client.clear();
});

it("warns when the bound agent is no longer in OMA", async () => {
  const { client } = mount("agent_gone");
  expect(
    await screen.findByText("The linked OMA agent is unavailable. Select another agent."),
  ).toBeInTheDocument();
  client.clear();
});

it("says so when OMA has no agents and offers a refresh", async () => {
  mocks.listOMAAgents.mockResolvedValue([]);
  const { client } = mount("");
  expect(
    await screen.findByText(
      "No agents available. Create an agent in Open Managed Agents, then refresh.",
    ),
  ).toBeInTheDocument();
  expect(screen.getByRole("combobox", { name: "OMA agent" })).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Refresh list" }));
  await waitFor(() => expect(mocks.listOMAAgents).toHaveBeenCalledTimes(2));
  client.clear();
});

it("shows why the list could not be read", async () => {
  mocks.listOMAAgents.mockRejectedValue(new Error("OMA API returned HTTP 502"));
  const { client } = mount("");
  expect(await screen.findByRole("alert")).toHaveTextContent("OMA API returned HTTP 502");
  client.clear();
});
