import { Events } from "@wailsio/runtime";
import { UIService, Theme, ViewMode } from "../bindings/dotway.dev/desktop";
import type {
  AppSnapshot,
  EnrollmentEvent,
  UIPreferences,
} from "../bindings/dotway.dev/desktop";
import "./style.css";
import { translate, supportedLanguages } from "./i18n";

const params = new URLSearchParams(globalThis.location.search);
const windowKind = params.get("window") ?? "main";
const app = document.querySelector<HTMLDivElement>("#app")!;

const icon = (name: string, className = "") => `
  <svg class="tabler-icon ${className}" aria-hidden="true" viewBox="0 0 24 24">
    <use href="/tabler-icons.svg#ti-${name}"></use>
  </svg>`;

const icons = {
  more: icon("dots-vertical"),
  check: icon("check", "check-icon"),
  settings: icon("settings"),
  update: icon("arrow-up"),
  defaultView: icon("layout-dashboard"),
  advancedView: icon("layout-sidebar-right"),
};

const escapeHTML = (value: string) =>
  value.replace(/[&<>"']/g, (char) => ({
    "&": "&amp;",
    "<": "&lt;",
    ">": "&gt;",
    '"': "&quot;",
    "'": "&#039;",
  }[char] ?? char));

const setText = (selector: string, value: string) => {
  const node = document.querySelector<HTMLElement>(selector);
  if (node) node.textContent = value;
};

const applyTheme = (theme: Theme) => {
  if (theme === Theme.ThemeDark) {
    document.documentElement.dataset.theme = "dark";
  } else if (theme === Theme.ThemeLight) {
    document.documentElement.dataset.theme = "light";
  } else {
    delete document.documentElement.dataset.theme;
  }
};

const formatLocalDateTime = (value: Date) => value.toLocaleString([], {
  year: "numeric",
  month: "short",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

const localizeActivityLog = (raw: string) => raw.split("\n").map((line) => {
  if (/recent activity.*\(utc\)/i.test(line)) return "Recent activity";
  const match = line.match(/^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2})(?::(\d{2}))?\s+(.*)$/);
  if (!match) return line;
  const timestamp = new Date(`${match[1]}T${match[2]}:${match[3] ?? "00"}Z`);
  if (Number.isNaN(timestamp.getTime())) return line;
  return `${formatLocalDateTime(timestamp)}  ${match[4]}`;
}).join("\n");

const showToast = (message: string, kind: "info" | "error" = "info") => {
  const toast = document.querySelector<HTMLDivElement>("#toast");
  if (!toast) return;
  toast.textContent = message;
  toast.dataset.kind = kind;
  toast.classList.add("visible");
  window.setTimeout(() => toast.classList.remove("visible"), 4200);
};

if (windowKind === "settings") {
  void renderSettings();
} else {
  void renderMain();
}

async function renderMain() {
  let prefs = await UIService.GetPreferences();
  const t = (text: string) => translate(prefs.language, text);
  document.documentElement.lang = prefs.language;
  applyTheme(prefs.theme);
  let snapshot = await UIService.Snapshot();
  let sendingIntent = false;
  let intendedOn: boolean | null = null;
  let intentVersion = 0;
  let submittedVersion = 0;
  let refreshVersion = 0;
  let refreshInFlight = false;
  let refreshQueued = false;
  let menuOpen = false;
  let activityTimer: number | undefined;
  const initialMode = prefs.viewMode;

  app.innerHTML = `
    <main class="app-window main-window" data-view="${initialMode}">
      <header class="app-titlebar">
        <div class="title-brand">
          <img src="/dotway-logo.png" alt="" />
          <span>Dotway</span>
        </div>
      </header>

      <section class="main-surface">
        <div class="main-header">
          <div class="view-indicator" aria-live="polite">
            ${icons.defaultView}
            <span id="view-label">${t("Default View")}</span>
          </div>
          <div class="menu-anchor">
            <button id="more-button" class="icon-button more-button" type="button" aria-haspopup="menu" aria-expanded="false">
              <span aria-hidden="true">${icons.more}</span>
              <i class="status-dot" aria-hidden="true" hidden></i>
            </button>
            <div id="more-menu" class="overflow-menu" role="menu" hidden>
              <button type="button" data-menu="update" role="menuitem">
                <span class="menu-icon accent">${icons.update}</span><span>${t("Update")}</span>
              </button>
              <button type="button" data-menu="settings" role="menuitem">
                <span class="menu-icon">${icons.settings}</span><span>${t("Settings…")}</span><kbd>Ctrl+,</kbd>
              </button>
              <div class="menu-separator"></div>
              <button type="button" data-menu="default" role="menuitemradio">
                <span class="menu-icon">${icons.defaultView}</span><span>${t("Default View")}</span><b class="menu-check" data-check="default"></b>
              </button>
              <button type="button" data-menu="advanced" role="menuitemradio">
                <span class="menu-icon">${icons.advancedView}</span><span>${t("Advanced View")}</span><b class="menu-check" data-check="advanced"></b>
              </button>
            </div>
          </div>
        </div>

        <div class="main-layout">
          <section class="connection-pane">
            <button id="connection-switch" class="connection-switch" type="button" role="switch" aria-checked="false">
              <span class="switch-thumb"></span>
            </button>
            <div id="connection-state" class="connection-state">${t("Checking…")}</div>
            <div id="device-meta" class="device-meta"></div>
            <div id="connection-detail" class="connection-detail"></div>
            <div id="connection-attention" class="connection-attention" hidden></div>
          </section>

          <section class="log-pane" aria-label="${t("Activity log")}">
            <header>
              <span class="terminal-glyph">${icon("terminal-2")}</span>
              <strong>${t("Activity")}</strong>
              <span class="safe-badge">${t("Private")}</span>
            </header>
            <pre id="activity-log">${t("Loading safe activity…")}</pre>
          </section>
        </div>
      </section>
      <div id="toast" class="toast" role="status" aria-live="polite"></div>
    </main>
  `;

  const surface = document.querySelector<HTMLElement>(".main-window")!;
  const switchButton = document.querySelector<HTMLButtonElement>("#connection-switch")!;
  const moreButton = document.querySelector<HTMLButtonElement>("#more-button")!;
  const menu = document.querySelector<HTMLDivElement>("#more-menu")!;
  const refreshUpdateBadge = async () => {
    const status = await UIService.GetUpdateStatus();
    const dot = moreButton.querySelector<HTMLElement>(".status-dot")!;
    dot.hidden = !status.available;
    moreButton.title = status.available ? `${t("Update available")} · ${status.latestVersion}` : "";
  };

  const applySnapshot = (next: AppSnapshot) => {
    snapshot = next;
    const connected = next.state === "Connected";
    const wanted = intendedOn ?? next.switchOn;
    const pending = intendedOn !== null || next.connectionPending || ["Connecting", "Reconnecting", "Disconnecting", "Signing in"].includes(next.state);
    switchButton.classList.toggle("on", wanted);
    switchButton.classList.toggle("pending", pending);
    switchButton.setAttribute("aria-checked", String(wanted));
    switchButton.setAttribute("aria-busy", String(pending));
    switchButton.setAttribute(
      "aria-label",
      t(wanted ? "Disconnect Dotway" : next.enrolled ? "Connect Dotway" : "Enroll and connect Dotway"),
    );
    setText("#connection-state", t(intendedOn === null ? next.state : intendedOn ? "Connecting…" : "Disconnecting…"));
    setText("#device-meta", [next.deviceName, next.environment].filter(Boolean).join(" · "));
    setText("#connection-detail", next.detail ? t(next.detail) : (connected ? t("Securely connected and ready") : ""));
    const attention = document.querySelector<HTMLElement>("#connection-attention")!;
    if (next.attention) {
      attention.hidden = false;
      attention.textContent = next.attention;
    } else {
      attention.hidden = true;
      attention.textContent = "";
    }
  };

  const syncViewControls = () => {
    surface.dataset.view = prefs.viewMode;
    setText("#view-label", t(prefs.viewMode === ViewMode.ViewModeAdvanced ? "Advanced View" : "Default View"));
    const checks = document.querySelectorAll<HTMLElement>("[data-check]");
    checks.forEach((check) => {
      check.innerHTML = check.dataset.check === prefs.viewMode ? icons.check : "";
    });
    if (prefs.viewMode === ViewMode.ViewModeAdvanced) {
      startActivityPolling();
    } else {
      stopActivityPolling();
    }
  };

  const setViewMode = async (mode: ViewMode) => {
    if (prefs.viewMode === mode) return;
    try {
      await UIService.SavePreferences({ viewMode: mode, advancedViewEnabled: true });
      prefs = await UIService.GetPreferences();
      syncViewControls();
    } catch (error) {
      console.error("change view mode", error);
      showToast(t("Could not change the view."), "error");
    }
  };

  const closeMenu = () => {
    menuOpen = false;
    menu.hidden = true;
    moreButton.setAttribute("aria-expanded", "false");
  };

  const refresh = async () => {
    if (refreshInFlight) {
      refreshQueued = true;
      return;
    }
    refreshInFlight = true;
    const fetchVersion = ++refreshVersion;
    const requestedAt = intentVersion;
    const maySettleIntent = !sendingIntent && submittedVersion === intentVersion;
    try {
      const next = await UIService.Snapshot();
      // A response begun before the latest click or a newer poll cannot
      // overwrite the user's target with an older Core snapshot.
      if (fetchVersion !== refreshVersion || requestedAt !== intentVersion) return;
      if (maySettleIntent) intendedOn = null;
      applySnapshot(next);
    } catch (error) {
      console.error("refresh snapshot", error);
      if (fetchVersion === refreshVersion && requestedAt === intentVersion && maySettleIntent) {
        intendedOn = null;
        applySnapshot(snapshot);
        showToast(t("Could not verify the connection state. Try again or open Diagnostics."), "error");
      }
    } finally {
      refreshInFlight = false;
      if (refreshQueued) {
        refreshQueued = false;
        void refresh();
      }
    }
  };

  const submitConnectionIntent = async () => {
    if (sendingIntent) return;
    sendingIntent = true;
    try {
      while (submittedVersion < intentVersion) {
        const version = intentVersion;
        const wanted = intendedOn ?? snapshot.switchOn;
        try {
          const result = wanted ? await UIService.Connect() : await UIService.Disconnect();
          if (version === intentVersion) showToast(result.message);
        } catch (error) {
          if (version === intentVersion) showToast(String(error), "error");
        }
        submittedVersion = version;
      }
    } finally {
      sendingIntent = false;
      void refresh();
    }
  };

  const refreshActivity = async () => {
    if (prefs.viewMode !== ViewMode.ViewModeAdvanced) return;
    const target = document.querySelector<HTMLPreElement>("#activity-log");
    if (!target) return;
    try {
      const safeActivity = localizeActivityLog(await UIService.ActivityLog());
      const system = [
        `${t("Status")}   ${t(snapshot.state)}`,
        `${t("Device")}   ${snapshot.deviceName} · ${snapshot.environment}`,
        `${t("Agent")}    ${t(snapshot.serviceRunning ? "Running" : "Stopped")}`,
        `${t("Updated")}  ${formatLocalDateTime(new Date())}`,
        "",
        safeActivity,
      ];
      target.textContent = system.join("\n");
    } catch (error) {
      target.textContent = t("Activity is unavailable. Open Diagnostics for details.");
    }
  };

  function startActivityPolling() {
    stopActivityPolling();
    void refreshActivity();
    activityTimer = window.setInterval(() => void refreshActivity(), 3000);
  }

  function stopActivityPolling() {
    if (activityTimer !== undefined) {
      window.clearInterval(activityTimer);
      activityTimer = undefined;
    }
  }

  switchButton.addEventListener("click", () => {
    intendedOn = !(intendedOn ?? snapshot.switchOn);
    intentVersion++;
    applySnapshot(snapshot);
    void submitConnectionIntent();
  });

  moreButton.addEventListener("click", (event) => {
    event.stopPropagation();
    menuOpen = !menuOpen;
    menu.hidden = !menuOpen;
    moreButton.setAttribute("aria-expanded", String(menuOpen));
  });

  document.addEventListener("click", (event) => {
    if (!menuOpen) return;
    if (!(event.target as HTMLElement).closest?.(".menu-anchor")) closeMenu();
  });

  menu.addEventListener("click", async (event) => {
    const target = (event.target as HTMLElement).closest<HTMLButtonElement>("button[data-menu]");
    if (!target || target.disabled) return;
    const action = target.dataset.menu;
    closeMenu();
    if (action === "settings") {
      await UIService.OpenSettings();
    } else if (action === "update") {
      await UIService.OpenSettingsTab("updates");
    } else if (action === "default") {
      await setViewMode(ViewMode.ViewModeDefault);
    } else if (action === "advanced") {
      await setViewMode(ViewMode.ViewModeAdvanced);
    }
  });

  document.addEventListener("keydown", (event) => {
    if ((event.ctrlKey || event.metaKey) && event.key === ",") {
      event.preventDefault();
      void UIService.OpenSettings();
    }
    if (event.key === "Escape") closeMenu();
  });

  Events.On("dotway:enrollment", (event: { data?: EnrollmentEvent }) => {
    const result = event.data;
    if (result?.message) showToast(t(result.message), result.ok ? "info" : "error");
    void refresh();
  });
  Events.On("dotway:update-status", () => void refreshUpdateBadge());
  Events.On("dotway:preferences-changed", async () => {
    const previousLanguage = prefs.language;
    prefs = await UIService.GetPreferences();
    if (previousLanguage !== prefs.language) { globalThis.location.reload(); return; }
    applyTheme(prefs.theme);
    syncViewControls();
    void refreshUpdateBadge();
  });
  void refreshUpdateBadge();

  applySnapshot(snapshot);
  syncViewControls();
  window.setInterval(() => void refresh(), 3000);
}

async function renderSettings() {
  let prefs = await UIService.GetPreferences();
  const t = (text: string) => translate(prefs.language, text);
  document.documentElement.lang = prefs.language;
  applyTheme(prefs.theme);
  let settingsState = await UIService.SettingsState();
  let updateStatus = await UIService.GetUpdateStatus();
  let snapshot = await UIService.DetailedSnapshot();
  let selectedTab = params.get("tab") ?? "general";
  const allowedTabs = new Set([
    "general", "connection", "privacy", "updates", "diagnostics", "about",
  ]);
  if (!allowedTabs.has(selectedTab)) selectedTab = "general";

  const tabs = [
    ["general", "settings", t("General")],
    ["connection", "plug-connected", t("Connection")],
    ["privacy", "shield-lock", t("Privacy")],
    ["updates", "download", t("Updates")],
    ["diagnostics", "activity", t("Diagnostics")],
    ["about", "info-circle", t("About")],
  ];

  app.innerHTML = `
    <main class="app-window settings-window">
      <header class="app-titlebar">
        <div class="title-brand">
          <img src="/dotway-logo.png" alt="" />
          <span>${t("Dotway Settings")}</span>
        </div>
      </header>
      <div class="settings-layout">
        <nav class="settings-nav" aria-label="${t("Settings sections")}">
          ${tabs.map(([id, iconName, label]) => `
            <button type="button" data-tab="${id}" class="${id === selectedTab ? "active" : ""}">
              <span class="nav-icon">${icon(iconName)}</span><span>${label}</span>
            </button>
          `).join("")}
        </nav>
        <section id="settings-content" class="settings-content"></section>
      </div>
      <div id="toast" class="toast" role="status" aria-live="polite"></div>
    </main>
  `;

  const content = document.querySelector<HTMLElement>("#settings-content")!;

  const savePrefs = async (next: Partial<UIPreferences>) => {
    try {
      await UIService.SavePreferences(next);
      prefs = await UIService.GetPreferences();
      applyTheme(prefs.theme);
    } catch (error) {
      showToast(t("Could not save preferences."), "error");
      prefs = await UIService.GetPreferences();
    }
  };

  const renderTab = () => {
    document.querySelectorAll<HTMLButtonElement>("[data-tab]").forEach((button) => {
      button.classList.toggle("active", button.dataset.tab === selectedTab);
    });
    switch (selectedTab) {
      case "general":
        content.innerHTML = generalSettings();
        bindGeneral();
        break;
      case "connection":
        content.innerHTML = connectionSettings();
        bindConnection();
        break;
      case "privacy":
        content.innerHTML = privacySettings();
        bindPrivacy();
        break;
      case "updates":
        content.innerHTML = updateSettings();
        bindUpdates();
        break;
      case "diagnostics":
        content.innerHTML = diagnosticsSettings();
        bindDiagnostics();
        break;
      case "about":
        content.innerHTML = aboutSettings();
        break;
    }
  };

  const infoTip = (text: string) => text ? `
    <span class="info-tip" role="img" aria-label="${escapeHTML(t(text))}" title="${escapeHTML(t(text))}">${icon("info-circle")}</span>` : "";

  const settingToggle = (id: string, label: string, description: string, checked: boolean, tooltip = "") => `
    <label class="setting-row toggle-row" for="${id}">
      <span><strong>${t(label)}</strong><small>${t(description)}${infoTip(tooltip)}</small></span>
      <input id="${id}" type="checkbox" ${checked ? "checked" : ""} />
      <i class="toggle-ui" aria-hidden="true"></i>
    </label>
  `;

  const sectionHeader = (name: string, description = "") => `
    <header class="settings-section-header">
      <span>${t(name).toUpperCase()}</span>
      ${description ? `<p>${t(description)}</p>` : ""}
    </header>
  `;

  function generalSettings() {
    return `
      ${sectionHeader("General")}
      <div class="setting-row">
        <span><strong>${t("Display Language")}</strong><small>${t("Choose the language for the Dotway interface.")}</small></span>
        <select id="language">
          ${supportedLanguages.map(lang => `<option value="${lang.code}" ${prefs.language === lang.code ? "selected" : ""}>${lang.label}</option>`).join("")}
        </select>
      </div>
      <div class="setting-row">
        <span><strong>${t("Theme")}</strong><small>${t("Choose light or dark, or follow your system appearance.")}</small></span>
        <select id="theme">
          <option value="system" ${prefs.theme === Theme.ThemeSystem ? "selected" : ""}>${t("System")}</option>
          <option value="light" ${prefs.theme === Theme.ThemeLight ? "selected" : ""}>${t("Light")}</option>
          <option value="dark" ${prefs.theme === Theme.ThemeDark ? "selected" : ""}>${t("Dark")}</option>
        </select>
      </div>
      <div class="settings-divider"></div>
      ${settingToggle("launch-login", "Launch Dotway at login", "Start the desktop interface at login, independently of the Agent.", settingsState.launchAtLogin)}
      ${settingToggle("connect-startup", "Connect on Startup", "Start the background Agent when its service starts.", settingsState.connectOnStartup, "Turning this off keeps pairing but preserves the stopped state after the next login.")}
      ${settingToggle("show-window", "Show window after startup", "When off, Dotway stays in the system tray or menu bar.", prefs.showWindowOnStartup)}
      <p class="settings-footnote">${t("Device approval and tool access remain managed by Dotway Core and the Portal.")}</p>
    `;
  }

  function connectionSettings() {
    return `
      ${sectionHeader("Connection")}
      <div class="info-card">
        <div><span>${t("Status")}</span><strong>${escapeHTML(t(snapshot.state))}</strong></div>
        <div><span>${t("Device")}</span><strong>${escapeHTML(snapshot.deviceName)}</strong></div>
        <div><span>${t("Environment")}</span><strong>${escapeHTML(snapshot.environment)}</strong></div>
        <div><span>${t("Enrollment")}</span><strong>${t(snapshot.enrolled ? "Enrolled" : "Not enrolled")}</strong></div>
      </div>
      <p class="body-copy">${escapeHTML(t(snapshot.detail))}</p>
      <div class="settings-actions">
        <button id="open-portal" class="primary-button small icon-label" type="button">${icon("external-link")}<span>${t("Open Portal")}</span></button>
        <button id="logout-profile" class="secondary-button icon-label" type="button">${icon("logout")}<span>${t("Log out")}</span></button>
      </div>
    `;
  }

  function privacySettings() {
    return `
      ${sectionHeader("Privacy")}
      ${settingToggle("computer-use", "Computer Use on this computer", "Local kill switch: off blocks screen and input tools here, even when the Portal allows them.", settingsState.computerUseEnabled, "The device owner turns Computer Use on for this device in the Dotway Portal; this switch can only block it locally. OS screen and input consent still applies.")}
      <div class="settings-divider"></div>
      <div class="permission-list compact-permissions">
        <div><strong>${t("Device approval")}</strong><span>${t("Owned and approved in Portal.")}</span></div>
        <div><strong>${t("Computer Use")}</strong><span>${t("Turned on per device by its owner in Portal.")}</span></div>
        <div><strong>${t("OS consent")}</strong><span>${t("Screen and input permissions stay under the operating system.")}</span></div>
      </div>
      <p class="settings-footnote">${t("Stopping the Agent keeps pairing and device identity.")}</p>
    `;
  }

  function updateSettings() {
    const state = updateStatus;
    const message = state.error ? t(state.error) : state.available ? t("A new release is available") : state.checkedAt ? t("No newer eligible release found") : t("Not checked yet");
    return `
      ${sectionHeader("Updates")}
      ${settingToggle("updates-auto", "Automatic checks", "Check periodically for new official releases.", prefs.checkUpdatesAutomatically)}
      <div class="setting-row">
        <span><strong>${t("Channel")}</strong><small>${t("Stable is recommended.")}</small></span>
        <select id="updates-channel">
          <option value="stable" ${prefs.updateChannel === "stable" ? "selected" : ""}>${t("Stable")}</option>
          <option value="rc" ${prefs.updateChannel === "rc" ? "selected" : ""}>${t("Release Candidate")}</option>
        </select>
      </div>
      <div class="info-card">
        <div><span>${t("Current version")}</span><strong>${escapeHTML(state.currentVersion)}</strong></div>
        <div><span>${t("Latest eligible release")}</span><strong>${escapeHTML(state.latestVersion || "—")}</strong></div>
        <div><span>${t("Last checked")}</span><strong>${state.checkedAt ? escapeHTML(formatLocalDateTime(new Date(state.checkedAt))) : t("Not checked yet")}</strong></div>
      </div>
      <p class="body-copy">${escapeHTML(message)}</p>
      <div class="settings-actions">
        <button id="check-updates" class="secondary-button icon-label" type="button">${icon("refresh")}<span>${t("Check for updates")}</span></button>
        <button id="open-releases" class="primary-button small icon-label" type="button">${icon("external-link")}<span>${t(state.available ? "View release and download" : "Open GitHub Releases")}</span></button>
      </div>
      <div class="notice-card compact-notice">
        ${icon("shield-lock")}
        <div><strong>${t("Verified packages only")}</strong><p>${t("Release discovery does not verify the installer. Check the signed checksum before installation.")}</p></div>
      </div>
    `;
  }

  function diagnosticsSettings() {
    return `
      ${sectionHeader("Diagnostics")}
      <div class="info-card">
        <div><span>${t("Desktop")}</span><strong>${escapeHTML(snapshot.desktopVersion)}</strong></div>
        <div><span>${t("Core")}</span><strong>${escapeHTML(snapshot.coreVersion)}</strong></div>
        <div><span>${t("Agent")}</span><strong>${t(snapshot.serviceRunning ? "Running" : snapshot.serviceInstalled ? "Stopped" : "Not installed")}</strong></div>
        <div><span>${t("Autostart")}</span><strong>${t(snapshot.serviceEnabled ? "Enabled" : "Disabled")}</strong></div>
        <div><span>${t("Attention")}</span><strong>${escapeHTML(snapshot.attention || t("None"))}</strong></div>
      </div>
      <div class="notice-card compact-notice">
        ${icon("terminal-2")}
        <div><strong>${t("Go Core + Wails UI")}</strong><p>${t("Connection, enrollment and tool execution remain in the native Core.")}</p></div>
      </div>
      <div class="settings-actions">
        <button id="diag-open-logs" class="secondary-button icon-label" type="button">${icon("folder-open")}<span>${t("Open logs")}</span></button>
        <button id="diag-export" class="secondary-button icon-label" type="button">${icon("file-export")}<span>${t("Export")}</span></button>
      </div>
    `;
  }

  function aboutSettings() {
    return `
      ${sectionHeader("About")}
      <div class="info-card">
        <div><span>${t("Desktop")}</span><strong>${escapeHTML(snapshot.desktopVersion)}</strong></div>
        <div><span>${t("Core")}</span><strong>${escapeHTML(snapshot.coreVersion)}</strong></div>
        <div><span>${t("Platform")}</span><strong>${escapeHTML(navigator.platform || "Desktop")}</strong></div>
      </div>
      <p class="settings-footnote">${t("Native Go Core with a Wails v3 desktop interface.")}</p>
    `;
  }

  function bindGeneral() {
    document.querySelector<HTMLSelectElement>("#language")?.addEventListener("change", async (event) => {
      await savePrefs({ language: (event.target as HTMLSelectElement).value });
      globalThis.location.reload();
    });
    document.querySelector<HTMLInputElement>("#show-window")?.addEventListener("change", async (event) => {
      await savePrefs({ showWindowOnStartup: (event.target as HTMLInputElement).checked });
      renderTab();
    });
    document.querySelector<HTMLSelectElement>("#theme")?.addEventListener("change", async (event) => {
      await savePrefs({ theme: (event.target as HTMLSelectElement).value as Theme });
    });
    document.querySelector<HTMLInputElement>("#launch-login")?.addEventListener("change", async (event) => {
      const input = event.target as HTMLInputElement;
      try {
        await UIService.SetLaunchAtLogin(input.checked);
        settingsState = { ...settingsState, launchAtLogin: input.checked };
        prefs = await UIService.GetPreferences();
      } catch (error) {
        input.checked = !input.checked;
        showToast(String(error), "error");
      }
    });
    document.querySelector<HTMLInputElement>("#connect-startup")?.addEventListener("change", async (event) => {
      const input = event.target as HTMLInputElement;
      try {
        await UIService.SetConnectOnStartup(input.checked);
        settingsState = { ...settingsState, connectOnStartup: input.checked };
        snapshot = await UIService.Snapshot();
      } catch (error) {
        input.checked = !input.checked;
        showToast(String(error), "error");
      }
    });
  }

  function bindConnection() {
    document.querySelector("#open-portal")?.addEventListener("click", () => void UIService.OpenPortal().catch((e) => showToast(String(e), "error")));
    document.querySelector("#logout-profile")?.addEventListener("click", async () => {
      if (!globalThis.confirm(t("Log out this Dotway profile? The Agent will stop and this device will need a new enrollment before reconnecting."))) return;
      try {
        await UIService.LogoutProfile();
        snapshot = await UIService.Snapshot();
        showToast(t("Dotway profile logged out. Connect again to enroll this device."));
        renderTab();
      } catch (error) {
        showToast(String(error), "error");
      }
    });
  }

  function bindPrivacy() {
    document.querySelector<HTMLInputElement>("#computer-use")?.addEventListener("change", async (event) => {
      const input = event.target as HTMLInputElement;
      const requested = input.checked;
      input.disabled = true;
      try {
        await UIService.SetComputerUse(requested);
        settingsState = { ...settingsState, computerUseEnabled: requested };
        snapshot = await UIService.Snapshot();
        input.checked = snapshot.computerUseEnabled;
        showToast(t(snapshot.computerUseEnabled ? "Computer Use enabled." : "Computer Use disabled."));
      } catch (error) {
        input.checked = !requested;
        showToast(String(error), "error");
      } finally {
        input.disabled = false;
      }
    });
  }

  function bindUpdates() {
    document.querySelector<HTMLInputElement>("#updates-auto")?.addEventListener("change", async (event) => {
      await savePrefs({ checkUpdatesAutomatically: (event.target as HTMLInputElement).checked });
      renderTab();
    });
    document.querySelector<HTMLSelectElement>("#updates-channel")?.addEventListener("change", async (event) => {
      await savePrefs({ updateChannel: (event.target as HTMLSelectElement).value });
      updateStatus = await UIService.GetUpdateStatus();
      renderTab();
    });
    document.querySelector<HTMLButtonElement>("#check-updates")?.addEventListener("click", async (event) => {
      const button = event.currentTarget as HTMLButtonElement;
      button.disabled = true;
      try { updateStatus = await UIService.CheckForUpdates(); }
      catch (error) { showToast(String(error), "error"); }
      if (selectedTab === "updates") renderTab();
    });
    document.querySelector("#open-releases")?.addEventListener("click", () => void UIService.OpenOfficialReleases().catch(error => showToast(String(error), "error")));
  }

  function bindDiagnosticButtons(logSelector: string, exportSelector: string) {
    document.querySelector(logSelector)?.addEventListener("click", () => {
      void UIService.OpenLogsFolder().catch((error) => showToast(String(error), "error"));
    });
    document.querySelector(exportSelector)?.addEventListener("click", async () => {
      try {
        const path = await UIService.ExportDiagnostics();
        showToast(`${t("Diagnostics exported to")} ${path}`);
      } catch (error) {
        showToast(String(error), "error");
      }
    });
  }

  function bindDiagnostics() {
    bindDiagnosticButtons("#diag-open-logs", "#diag-export");
  }

  document.querySelectorAll<HTMLButtonElement>("[data-tab]").forEach((button) => {
    button.addEventListener("click", () => {
      selectedTab = button.dataset.tab ?? "general";
      renderTab();
    });
  });

  Events.On("dotway:update-status", async () => {
    updateStatus = await UIService.GetUpdateStatus();
    if (selectedTab === "updates") renderTab();
  });
  renderTab();
}
