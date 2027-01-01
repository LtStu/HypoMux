// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { SplitConfig, SplitReply, SplitStatus } from "../platform/services";
import { SplitPage } from "./SplitPage";

const split = vi.hoisted(() => ({
  state: vi.fn(), saveConfig: vi.fn(), start: vi.fn(), stop: vi.fn(),
  pause: vi.fn(), applyPriority: vi.fn(), restorePriority: vi.fn(), launch: vi.fn(),
}));
vi.mock("../platform/services", () => ({ appServices: { split } }));
vi.mock("../i18n/i18n", () => ({ useI18n: () => ({ locale: "en" }) }));
vi.mock("../platform/serialPoll", () => ({
  startSerialPoll(task: () => Promise<void>, _delay: number, options?: { immediate?: boolean }) {
    if (options?.immediate) void task();
    return () => {};
  },
}));

const config: SplitConfig = {
  version: 1, hotspot_adapter: "wifi-1", campus_adapter: "eth-1", listen_host: "127.0.0.1",
  socks_port: 10800, http_port: 10801, upstream: { mode: "none" }, dns: { mode: "adapter" },
  priority: { enabled: true, campus_metric: 10, hotspot_metric: 60, disable_minimize_connections: true },
  apps: [], paused: false,
};

function makeStatus(patch: Partial<SplitStatus> = {}): SplitStatus {
  return {
    version: "1.0.0", generated_at: new Date().toISOString(), config,
    config_path: "C:\\data\\split\\config.json", running: false,
    endpoints: { socks: "127.0.0.1:10800", http: "127.0.0.1:10801" },
    stats: { active: 0, total: 3, failed: 1, bytes_up: 2048, bytes_down: 4096 },
    adapters: [
      { id: "eth-1", name: "Ethernet", if_index: 1, type: "ethernet", up: true, ipv4: "10.0.0.2", metric: 25, auto_metric: true },
      { id: "wifi-1", name: "WLAN", if_index: 2, type: "wifi", up: true, ipv4: "192.168.43.5", metric: 25, auto_metric: true },
    ],
    hotspot: { role: "hotspot", adapter_id: "wifi-1", found: true, adapter: { id: "wifi-1", name: "WLAN", if_index: 2, type: "wifi", up: true, ipv4: "192.168.43.5", metric: 25, auto_metric: true } },
    campus: { role: "campus", adapter_id: "eth-1", found: true, adapter: { id: "eth-1", name: "Ethernet", if_index: 1, type: "ethernet", up: true, ipv4: "10.0.0.2", metric: 25, auto_metric: true } },
    hotspot_ready: true, paused: false, upstream_summary: "direct", elevated: true,
    priority_plan: { changes: [{ adapter_id: "eth-1", adapter_name: "Ethernet", if_index: 1, from: 25, from_auto: true, to: 10 }, { adapter_id: "wifi-1", adapter_name: "WLAN", if_index: 2, from: 25, from_auto: true, to: 60 }], disable_minimize_connections: true },
    nic_stats: [
      { id: "wifi-1", name: "WLAN", role: "hotspot", online: true, rx_bytes: 4096, tx_bytes: 2048, rx_rate: 1024, tx_rate: 512, available: true },
      { id: "eth-1", name: "Ethernet", role: "campus", online: true, rx_bytes: 8192, tx_bytes: 1024, rx_rate: 2048, tx_rate: 256, available: true },
    ],
    logs: [{ time: new Date().toISOString(), proto: "tcp", target: "example.com:443", mode: "hotspot", adapter: "WLAN", duration_ms: 120, bytes_up: 512, bytes_down: 4096 }],
    ...patch,
  };
}

const reply = (status: SplitStatus, extra: Partial<SplitReply> = {}): SplitReply => ({ status, ...extra });

beforeEach(() => {
  vi.resetAllMocks();
  split.state.mockResolvedValue(reply(makeStatus()));
  const running = makeStatus({ running: true });
  split.saveConfig.mockResolvedValue(reply(running));
  split.start.mockResolvedValue(reply(running));
  split.stop.mockResolvedValue(reply(makeStatus()));
  split.pause.mockResolvedValue(reply(running));
  split.applyPriority.mockResolvedValue(reply(running));
  split.restorePriority.mockResolvedValue(reply(running));
  split.launch.mockResolvedValue(reply(running));
});
afterEach(cleanup);

it("renders the chain, adapters, counters and logs from the service snapshot", async () => {
  split.state.mockResolvedValue(reply(makeStatus({ running: true })));
  render(<SplitPage />);
  expect(await screen.findByText("Split running")).toBeTruthy();
  expect(screen.getByText("Physical Split")).toBeTruthy();
  expect(screen.getAllByText("Hotspot egress").length).toBeGreaterThan(0);
  expect(screen.getByText("1.0 KB/s")).toBeTruthy();
  expect(screen.getByText("2.0 KB/s")).toBeTruthy();
  expect(screen.getByText("tcp example.com:443")).toBeTruthy();
  expect(screen.getByText(/3 total, 1 failed, 0 active/)).toBeTruthy();
});

it("starts, pauses, stops and manages the priority plan", async () => {
  const stopped = makeStatus({ running: false });
  const running = makeStatus({ running: true });
  split.state.mockResolvedValue(reply(stopped));
  split.start.mockResolvedValue(reply(running));
  split.pause.mockResolvedValue(reply(makeStatus({ running: true, paused: true })));
  split.stop.mockResolvedValue(reply(stopped));
  render(<SplitPage />);
  const start = await screen.findByRole("button", { name: "Start split" });
  fireEvent.click(start);
  await waitFor(() => expect(split.start).toHaveBeenCalledOnce());
  await screen.findByRole("button", { name: "Stop split" });

  fireEvent.click(screen.getByRole("button", { name: "Pause split" }));
  await waitFor(() => expect(split.pause).toHaveBeenCalledWith(true));
  await screen.findByRole("button", { name: "Resume split" });

  fireEvent.click(screen.getByRole("button", { name: "Apply priority" }));
  await waitFor(() => expect(split.applyPriority).toHaveBeenCalledOnce());
  const restore = screen.getByRole("button", { name: "Restore" });
  expect(restore).toHaveProperty("disabled", true);
  fireEvent.click(screen.getByRole("button", { name: "Stop split" }));
  await waitFor(() => expect(split.stop).toHaveBeenCalledOnce());
});

it("assigns adapter roles by saving the configuration", async () => {
  split.state.mockResolvedValue(reply(makeStatus({ config: { ...config, hotspot_adapter: "", campus_adapter: "" }, hotspot_ready: false })));
  split.saveConfig.mockImplementation(async (next: SplitConfig) => reply(makeStatus({ config: next })));
  const { container } = render(<SplitPage />);
  await waitFor(() => expect(container.querySelector(".split-adapters li")).toBeTruthy());
  const roles = container.querySelector(".split-adapters") as HTMLElement;
  const row = within(roles).getByText("WLAN").closest("li")!;
  fireEvent.click(within(row).getByRole("button", { name: "Set hotspot" }));
  await waitFor(() => expect(split.saveConfig).toHaveBeenCalledOnce());
  expect(split.saveConfig.mock.calls[0][0]).toMatchObject({ hotspot_adapter: "wifi-1", campus_adapter: "" });
  split.saveConfig.mockClear();
  const wired = within(roles).getByText("Ethernet").closest("li")!;
  fireEvent.click(within(wired).getByRole("button", { name: "Set wired" }));
  await waitFor(() => expect(split.saveConfig).toHaveBeenCalledOnce());
  expect(split.saveConfig.mock.calls[0][0]).toMatchObject({ campus_adapter: "eth-1" });
});

it("adds an application, requires saving before launch, then launches it", async () => {
  const withApp: SplitConfig = { ...config, apps: [{ id: "chrome", name: "Chrome", path: "C:\\Chrome\\chrome.exe", kind: "chromium", isolate_profile: undefined }] };
  split.state.mockResolvedValue(reply(makeStatus({ running: true })));
  split.saveConfig.mockResolvedValue(reply(makeStatus({ running: true, config: withApp })));
  split.launch.mockResolvedValue(reply(makeStatus({ running: true, config: withApp }), {
    launch: { app_id: "chrome", name: "Chrome", path: "C:\\Chrome\\chrome.exe", args: [], kind: "chromium", proxy_url: "http://127.0.0.1:10801", summary: "" },
  }));
  render(<SplitPage />);
  fireEvent.change(await screen.findByLabelText("Display name (optional)"), { target: { value: "Chrome" } });
  fireEvent.change(screen.getByLabelText("Program path"), { target: { value: "C:\\Chrome\\chrome.exe" } });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));
  expect(screen.getByText("The list changed. Save settings before launching an app.")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Launch" })).toHaveProperty("disabled", true);

  fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
  await waitFor(() => expect(split.saveConfig).toHaveBeenCalledOnce());
  expect(split.saveConfig.mock.calls[0][0].apps).toEqual([{ id: "chrome", name: "Chrome", path: "C:\\Chrome\\chrome.exe", kind: "chromium", isolate_profile: undefined }]);
  const launch = await screen.findByRole("button", { name: "Launch" });
  expect(launch).toHaveProperty("disabled", false);
  fireEvent.click(launch);
  await waitFor(() => expect(split.launch).toHaveBeenCalledWith("chrome"));
  expect(await screen.findByText("Chrome launched through the local proxy")).toBeTruthy();
});

it("shows service errors without discarding the snapshot", async () => {
  split.state.mockResolvedValue(reply(makeStatus()));
  split.start.mockResolvedValue({ status: makeStatus(), error: "热点网卡未连接或没有可用的 IPv4 地址" });
  render(<SplitPage />);
  fireEvent.click(await screen.findByRole("button", { name: "Start split" }));
  expect(await screen.findByText("The split operation failed. Check adapters and ports.")).toBeTruthy();
  expect(screen.getByText("Show original")).toBeTruthy();
  expect(screen.getAllByText("WLAN").length).toBeGreaterThan(0);
});

it("survives null slices from Go JSON (changes/apps/adapters) instead of white-screening", async () => {
  const s = makeStatus();
  const payload = {
    ...s,
    adapters: null,
    nic_stats: null,
    logs: null,
    config: { ...s.config, apps: null },
    priority_plan: { changes: null, disable_minimize_connections: true },
  } as unknown as SplitStatus;
  split.state.mockResolvedValue(reply(payload));
  const { container } = render(<SplitPage />);
  expect(await screen.findByText("Off")).toBeTruthy();
  expect(screen.getByText("Physical Split")).toBeTruthy();
  expect(container.querySelector(".split-page")).toBeTruthy();
});

it("keeps the rest of the app usable if a render error escapes", async () => {
  // Force an unexpected shape past the optional chains to exercise the boundary.
  const payload = { ...makeStatus(), stats: null } as unknown as SplitStatus;
  split.state.mockResolvedValue(reply(payload));
  const spy = vi.spyOn(console, "error").mockImplementation(() => {});
  render(<SplitPage />);
  expect(await screen.findByText(/The physical split page could not be displayed/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Reload page" })).toBeTruthy();
  spy.mockRestore();
});
