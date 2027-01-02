import { Events } from "@wailsio/runtime";
import { UIService, Theme, ViewMode } from "../bindings/dotway.dev/desktop";
import type {
  AppSnapshot,
  EnrollmentEvent,
  SystemPermission,
  UIPreferences,
} from "../bindings/dotway.dev/desktop";
import "./style.css";
import { translate, supportedLanguages } from "./i18n";
import { restartAvailability, restartOutcome } from "./permission-restart";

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

// The web view of the macOS App shows no confirm() and answers no at once. The
// one on Linux puts the address of the page above the question, with English
// buttons. So the page asks there itself.
const confirmed = (message: string, action: string, cancel: string): Promise<boolean> => {
  if (!/^(Mac|Linux)/.test(navigator.platform)) return Promise.resolve(globalThis.confirm(message));
  const dialog = document.createElement("dialog");
  dialog.className = "page-confirm";
  dialog.innerHTML = `
    <form method="dialog">
      <p>${escapeHTML(message)}</p>
      <div class="settings-actions">
        <button class="secondary-button" value="">${escapeHTML(cancel)}</button>
        <button class="primary-button small" value="yes">${escapeHTML(action)}</button>
      </div>
    </form>`;
  document.body.append(dialog);
  return new Promise((resolve) => {
    dialog.addEventListener("close", () => {
      dialog.remove();
      resolve(dialog.returnValue === "yes");
    }, { once: true });
    dialog.showModal();
  });
};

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
            <button id="permission-alert" class="icon-button permission-alert" type="button" title="${t("Permissions need attention")}" aria-label="${t("Permissions need attention")}" hidden>
              ${icon("alert-triangle")}
            </button>
            <button id="more-button" class="icon-button more-button" type="button" aria-haspopup="menu" aria-expanded="false">
              <span aria-hidden="true">${icons.more}</span>
              <i class="status-dot" aria-hidden="true" hidden></i>
            </button>
            <div id="more-menu" class="overflow-menu" role="menu" hidden>
              <button type="button" data-menu="update" role="menuitem">
                <span class="menu-icon accent">${icons.update}</span><span>${t("Update")}</span>
              </button>
              <button type="button" data-menu="settings" role="menuitem">
                <span class="menu-icon">${icons.settings}</span><span>${t("Settings…")}</span><kbd>${navigator.platform.startsWith("Mac") ? "⌘," : "Ctrl+,"}</kbd>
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
            <button id="setup-support" class="setup-support" type="button">${t("Help me connect Dotway")}</button>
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
  document.querySelector("#setup-support")?.addEventListener("click", () => void UIService.OpenSupportPortal().catch((e) => showToast(String(e), "error")));
  const moreButton = document.querySelector<HTMLButtonElement>("#more-button")!;
  const menu = document.querySelector<HTMLDivElement>("#more-menu")!;
  const permissionAlert = document.querySelector<HTMLButtonElement>("#permission-alert")!;
  permissionAlert.addEventListener("click", () => void UIService.OpenSettingsTab("permissions"));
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
    permissionAlert.hidden = !next.permissionsAttention;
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
  let permissions: SystemPermission[] = snapshot.permissions ?? [];
  // Only on macOS and GNOME the Agent needs a permission of the person.
  // Elsewhere the tab stays away.
  const hasPermissions = permissions.length > 0 || selectedTab === "permissions";
  const allowedTabs = new Set([
    "general", "connection", "privacy", "permissions", "updates", "diagnostics", "about",
  ]);
  if (!allowedTabs.has(selectedTab)) selectedTab = "general";

  const tabs = [
    ["general", "settings", t("General")],
    ["connection", "plug-connected", t("Connection")],
    ["privacy", "shield-lock", t("Privacy")],
    ...(hasPermissions ? [["permissions", "accessible", t("Permissions")]] : []),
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
              <span class="nav-icon">${icon(iconName)}</span><span>${label}</span>${id === "permissions" ? `<i id="permission-dot" class="nav-dot" aria-hidden="true" hidden></i>` : ""}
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

  let permissionTimer: number | undefined;

  const renderTab = () => {
    window.clearInterval(permissionTimer);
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
      case "permissions":
        renderPermissions();
        void watchPermissions();
        permissionTimer = window.setInterval(() => void watchPermissions(), 2000);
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

  const permissionTexts: Record<string, { icon: string; name: string; description: string; open: string; again: string }> = {
    screen_recording: {
      icon: "device-desktop",
      name: "Screen Recording",
      description: "Lets the AI see this screen when you allow Computer Use.",
      open: "Open Screen Recording settings",
      again: "Open Screen Recording settings",
    },
    accessibility: {
      icon: "accessible",
      name: "Accessibility",
      description: "Lets the AI click and type when you allow Computer Use.",
      open: "Request Accessibility",
      again: "Open Accessibility settings",
    },
  };

  // On GNOME the Agent asks on its badge and GNOME in a dialog of its own: once for
  // the screen, mouse and keyboard together, or for one of them if the other is
  // there. There is no list in the system settings, so giving back works here.
  const gnomeStates: Record<string, { kind: string; label: string }> = {
    badge: { kind: "waiting", label: "Waiting for you on the badge" },
    system_dialog: { kind: "waiting", label: "Waiting for Share in the GNOME dialog" },
    computer_use_off: { kind: "unknown", label: "Computer Use is off" },
  };
  const gnomeLast: Record<string, { label: string }> = {
    declined: { label: "Last time you said no." },
    expired: { label: "Last time nobody answered." },
    failed: { label: "Last time GNOME gave no permission." },
  };

  // macOS 27 renamed the page that lets an app control others, and since 27.3
  // the person can choose single apps there.
  const newerControl = { icon: "accessible", name: "Control other apps", description: "Lets the AI click and type when you allow Computer Use." };
  const newerPages: Record<string, { text: typeof permissionTexts[string]; title: string; steps: string }> = {
    device_control: {
      text: { ...newerControl, open: "Request app control", again: "Open app control settings" },
      title: "macOS calls this page Device Control and Data Access",
      steps: "Turn on Dotway Agent in that list.",
    },
    app_protection_override: {
      text: { ...newerControl, open: "Request app control", again: "Open app control settings" },
      title: "macOS calls this page System & App Protection Override",
      steps: "Press + and select Dotway Agent. Choose Apps lets you pick apps with Ask First or At Any Time. For all apps, review Bypass System Protections and confirm in macOS only if you trust Dotway with control of your Mac and access to its data.",
    },
  };
  const permissionText = (item: SystemPermission) => newerPages[item.setting]?.text ?? permissionTexts[item.id];

  const permissionState = (item: SystemPermission) => gnomeStates[item.pending || item.blocked]
    ?? (item.restartRequired
    ? { kind: "restart", label: "Granted, restart needed" }
    : item.state === "granted" && item.limited ? { kind: "granted", label: "Granted for chosen apps" }
    : item.state === "granted" ? { kind: "granted", label: item.id === "accessibility" ? "Granted for all apps" : "Granted" }
    : item.state === "not_granted" ? { kind: "missing", label: "Not Granted" }
    : { kind: "unknown", label: "Not checked" });

  const gnomeTexts: Record<string, { icon: string; name: string; description: string; steps: string }> = {
    screen_recording: {
      icon: "device-desktop",
      name: "See the screen",
      description: "Lets the AI take pictures of the display you choose while Computer Use is on.",
      steps: "Press Allow on the Dotway badge at the top of the screen. Then choose the display in the Share Screen dialog of GNOME, keep “Remember this selection” ticked and press Share. Before that Dotway has no permission.",
    },
    remote_input: {
      icon: "accessible",
      name: "Use mouse and keyboard",
      description: "Lets the AI click and type on the display you choose while Computer Use is on.",
      steps: "Choose on the Dotway badge what you allow. Then choose the display in the Remote Desktop dialog of GNOME, turn “Allow Remote Interaction” on, keep “Remember This Selection” ticked and press Share. Before that Dotway has no permission.",
    },
  };
  const gnomeAllowed = (item: SystemPermission) => item.id !== "remote_input" || item.state !== "granted" ? ""
    : !item.devices.includes("keyboard") ? t("Allowed: mouse only.")
    : item.clipboard ? t("Allowed: mouse, keyboard, and the clipboard for letters that your keyboard does not have.")
    : t("Allowed: mouse and keyboard.");
  const togetherSteps = "Choose “See and control” on the Dotway badge at the top of the screen. GNOME then opens one Remote Desktop dialog for both: choose the display, turn “Allow Remote Interaction” on, keep “Remember This Selection” ticked and press Share. Before that Dotway has no permission.";
  const gnomeIdle = (item: SystemPermission) => item.state === "not_granted" && !item.pending && !item.blocked;

  function gnomeRow(item: SystemPermission) {
    const state = permissionState(item);
    const text = gnomeTexts[item.id];
    const granted = item.state === "granted";
    const since = granted && item.since ? `${t("Since")} ${formatLocalDateTime(new Date(item.since))}` : "";
    const last = !item.pending && !item.blocked && gnomeLast[item.last] ? t(gnomeLast[item.last].label) : "";
    const more = [gnomeAllowed(item), since || last].filter(Boolean).join(" ");
    // Mouse without keyboard is something to ask about again.
    const extend = granted && item.id === "remote_input" && !item.devices.includes("keyboard");
    return `
        <div>
          <span class="permission-icon">${icon(text.icon)}</span>
          <span class="permission-text"><strong>${t(text.name)}</strong><small>${t(text.description)}</small>${more ? `<small>${escapeHTML(more)}</small>` : ""}</span>
          <span class="permission-side">
            <b class="permission-state" data-kind="${state.kind}">${icon(state.kind === "granted" ? "check" : state.kind === "missing" ? "alert-triangle" : "info-circle")}${t(state.label)}</b>
            ${granted
              ? `${extend ? `<button class="secondary-button" type="button" data-permission="${item.id}">${t("Change…")}</button>` : ""}<button class="secondary-button" type="button" data-forget="${item.id}">${t("Take back")}</button>`
              : `<button class="primary-button small" type="button" data-permission="${item.id}" ${gnomeIdle(item) ? "" : "disabled"}>${t("Allow…")}</button>`}
          </span>
        </div>`;
  }

  function gnomePermissions(items: SystemPermission[]) {
    const next = items.find((item) => item.pending) ?? items.find(gnomeIdle);
    const both = items.length > 1 && items.every((item) => item.state === "not_granted");
    return `
      ${sectionHeader("Permissions", "GNOME asks you once in a dialog of its own and remembers your choice. You can take it back here at any time.")}
      <div class="permission-list system-permissions">${items.map(gnomeRow).join("")}
      </div>
      ${items.some((item) => item.state === "unknown") ? `
      <p class="body-copy">${t("Connect Dotway to check the permission. Only the running Agent knows it.")}</p>` : ""}
      ${items.some((item) => item.blocked) ? `
      <p class="body-copy">${t("Turn Computer Use on in the Dotway Portal first. Then the Agent can ask you.")}</p>` : ""}
      ${next ? `
      <div class="notice-card compact-notice">
        ${icon("info-circle")}
        <div><strong>${t("Two steps, both by you")}</strong><p>${t(both ? togetherSteps : gnomeTexts[next.id].steps)}</p></div>
      </div>` : ""}
      ${items.some((item) => item.together) ? `
      <p class="body-copy">${t("You allowed the screen, mouse and keyboard in one dialog of GNOME. Taking one back takes both back.")}</p>` : ""}
      ${items.some((item) => item.state === "granted") ? `
      <p class="body-copy">${t("Dotway asks again after Stop, after Computer Use was off, after a new sign-in or for another display.")}</p>` : ""}
      <p class="settings-footnote">${items.length > 1
        ? t("Files, commands and code tools work without these permissions. While the AI controls the screen, GNOME shows a sign in the top bar. Press it to stop the AI at once.")
        : t("Files, commands and code tools work without this permission. This Agent cannot click or type on GNOME Wayland.")}</p>
    `;
  }

  let agentRestart = 0; // when the person pressed the button, until the new Agent answers
  let agentRestartFinished = false;
  let restartFinishedAt = 0;
  let restartConfirming = false;
  let restartPermissionIDs: string[] = [];
  function permissionSettings() {
    const gnome = permissions.filter((item) => item.system === "gnome" && gnomeTexts[item.id]);
    if (gnome.length) return gnomePermissions(gnome);
    const known = permissions.filter((item) => permissionTexts[item.id]);
    const newer = known.find((item) => newerPages[item.setting] && (item.state !== "granted" || item.limited));
    const restartRequired = known.some((item) => item.restartRequired);
    const restart = restartAvailability(snapshot, restartRequired, !!agentRestart, restartConfirming);
    return `
      ${known.some((item) => newerPages[item.setting])
        ? sectionHeader("Permissions", "macOS lists Screen Recording under the name Dotway and app control under Dotway Agent. The state comes from macOS itself.")
        : sectionHeader("Permissions", "macOS lists Screen Recording under the name Dotway and Accessibility under Dotway Agent. The state comes from macOS itself.")}
      <div class="permission-list system-permissions">
        ${known.map((item) => {
          const text = permissionText(item);
          const state = permissionState(item);
          return `
          <div>
            <span class="permission-icon">${icon(text.icon)}</span>
            <span class="permission-text"><strong>${t(text.name)}</strong><small>${t(text.description)}</small></span>
            <span class="permission-side">
              <b class="permission-state" data-kind="${state.kind}">${icon(state.kind === "granted" ? "check" : state.kind === "unknown" ? "info-circle" : "alert-triangle")}${t(state.label)}</b>
              <button class="secondary-button" type="button" data-permission="${item.id}">${t(item.state === "granted" ? text.again : text.open)}</button>
            </span>
          </div>`;
        }).join("")}
      </div>
      ${known.length && restart.visible ? `
      <div class="settings-actions">
        <button id="restart-agent" class="primary-button small" type="button" ${restart.disabled ? "disabled" : ""}>${t(agentRestart ? "The Agent restarts…" : "Restart the Agent")}</button>
      </div>
      <p class="body-copy">${t("The connection is away for a few seconds. Your Mac does not restart.")}</p>` : ""}
      ${known.length === 0 || known.some((item) => item.state === "unknown") ? `
      <p class="body-copy">${t("Connect Dotway to check the permissions. Only the running Agent gets an answer from macOS.")}</p>` : ""}
      ${newer ? `
      <div class="notice-card compact-notice">
        ${icon("info-circle")}
        <div><strong>${t(newerPages[newer.setting].title)}</strong><p>${t(newerPages[newer.setting].steps)}</p></div>
      </div>` : ""}
      ${known.some((item) => item.state === "granted" && item.limited) ? `
      <div class="notice-card compact-notice">
        ${icon("info-circle")}
        <div><strong>${t("The AI can click and type only in the apps you chose")}</strong><p>${t("With Ask First, answer the macOS prompt and retry. Dotway never repeats the action automatically. Use the info button beside Dotway Agent to review your selection.")}</p></div>
      </div>` : ""}
      ${known.some((item) => item.state === "not_granted") ? `
      <div class="notice-card compact-notice">
        ${icon("info-circle")}
        <div><strong>${t("Already on in macOS, but not granted here?")}</strong><p>${t("Check the running Agent and restart it if prompted. If macOS still lists an older build, verify its identity before removing that entry and adding the current one.")}</p></div>
      </div>` : ""}
      ${restartRequired ? `
      <div class="notice-card compact-notice">
        ${icon("refresh")}
        <div><strong>${t("Restart the Agent to use the new permission")}</strong></div>
      </div>` : ""}
      <p class="settings-footnote">${t("Files, commands and code tools work without these permissions. Dotway does not need Full Disk Access or Input Monitoring.")}</p>
    `;
  }

  // The service says why in one known sentence. The runtime may wrap it.
  const permissionRefusals: { label: string }[] = [
    { label: "Connect Dotway first. Then macOS can list it." },
    { label: "Connect Dotway first. Only the running Agent can ask you." },
    { label: "The permission is already there." },
    { label: "Turn Computer Use on in the Dotway Portal first." },
    { label: "The screen is locked." },
    { label: "Sign in to Dotway again. This computer does not know its owner yet." },
    { label: "The badge is busy. Try again in a moment." },
    { label: "This desktop shows no badge or no dialog for it now." },
    { label: "The permission could not be taken back. Press Stop on the badge or turn Computer Use off." },
  ];
  const refusalOf = (error: unknown) => {
    const text = error instanceof Error ? error.message : String(error);
    return permissionRefusals.find(({ label }) => text.includes(label))?.label ?? permissionRefusals[0].label;
  };

  function renderPermissions() {
    content.innerHTML = permissionSettings();
    content.querySelectorAll<HTMLButtonElement>("[data-permission]").forEach((button) => {
      button.addEventListener("click", async () => {
        button.disabled = true;
        try {
          await UIService.OpenPermission(button.dataset.permission!);
        } catch (error) {
          console.error("open permission", error);
          showToast(t(refusalOf(error)), "error");
        } finally {
          button.disabled = false;
          void watchPermissions();
        }
      });
    });
    content.querySelectorAll<HTMLButtonElement>("[data-forget]").forEach((button) => button.addEventListener("click", async () => {
      const together = permissions.some((item) => item.id === button.dataset.forget && item.together);
      const question = together
        ? t("Take the screen, mouse and keyboard back? One dialog of GNOME allowed them, so they end together. The AI sees nothing and cannot click or type until you allow it again.")
        : button.dataset.forget === "remote_input"
        ? t("Take mouse and keyboard back? The AI cannot click or type until you allow it again.")
        : t("Take the screen permission back? The AI sees nothing until you allow it again.");
      if (!await confirmed(question, t("Take back"), t("Cancel"))) return;
      button.disabled = true;
      try {
        await UIService.ForgetPermission(button.dataset.forget!);
        showToast(t("The permission is taken back, here and in GNOME."));
      } catch (error) {
        console.error("forget permission", error);
        button.disabled = false;
        showToast(t(refusalOf(error)), "error");
      }
      void watchPermissions();
    }));
    content.querySelector("#restart-agent")?.addEventListener("click", async () => {
      if (agentRestart || restartConfirming || !snapshot.serviceRunning || snapshot.connectionPending) return;
      restartConfirming = true;
      renderPermissions();
      try {
        if (!await confirmed(t("Restart the Dotway Agent now? Running AI work on this computer stops."), t("Restart the Agent"), t("Cancel"))) return;
        // Recheck the actual Agent after the user confirms, not an older page snapshot.
        const latest = await UIService.Snapshot();
        permissionApplied = ++permissionRead;
        snapshot = latest;
        permissions = latest.permissions ?? permissions;
        if (!snapshot.serviceRunning || snapshot.connectionPending) return;
      } catch (error) {
        console.error("check running agent before restart", error);
        showToast(t("The background Agent could not start. Open Diagnostics for the reason."), "error");
        return;
      } finally {
        restartConfirming = false;
        if (selectedTab === "permissions") renderPermissions();
      }
      restartPermissionIDs = permissions.filter((item) => permissionTexts[item.id] && item.restartRequired).map((item) => item.id);
      const restartRequest = Date.now();
      permissionApplied = ++permissionRead; // Discard a read still in flight from the old Agent.
      agentRestart = restartRequest;
      agentRestartFinished = false;
      restartFinishedAt = 0;
      if (selectedTab === "permissions") renderPermissions();
      try {
        await UIService.RestartAgent();
        if (agentRestart !== restartRequest) return;
        agentRestartFinished = true;
        restartFinishedAt = Date.now();
        await watchPermissions();
      } catch (error) {
        console.error("restart agent", error);
        if (agentRestart !== restartRequest) return;
        agentRestart = 0;
        agentRestartFinished = false;
        restartFinishedAt = 0;
        if (selectedTab === "permissions") renderPermissions();
        showToast(t("The background Agent could not start. Open Diagnostics for the reason."), "error");
      }
    });
  }

  // A read started before the restart finished cannot confirm the new Agent.
  function followRestart(fresh: boolean) {
    if (!agentRestart || !agentRestartFinished) return;
    const state = restartOutcome(fresh, snapshot, restartPermissionIDs, permissions);
    if (state === "waiting" && Date.now() - restartFinishedAt < 40_000) return;
    const manual = restartPermissionIDs.length === 0;
    agentRestart = 0;
    agentRestartFinished = false;
    restartFinishedAt = 0;
    renderPermissions();
    const message = state === "reconnected" ? "The Agent restarted and reconnected."
      : state === "granted" ? "The Agent uses the new permission now."
      : state === "not_granted" ? "The permission needed by the Agent is not granted. Open its settings to allow it."
      : manual ? "The Agent has not reconnected yet. Open Diagnostics for the reason."
      : "The Agent has not confirmed the permission yet. Turn Dotway off and on.";
    showToast(t(message), state === "granted" || state === "reconnected" ? undefined : "error");
  }

  const showPermissionDot = () => {
    const dot = document.querySelector<HTMLElement>("#permission-dot");
    if (dot) dot.hidden = !permissions.some((item) => item.id !== "remote_input" && item.state === "not_granted" && !item.pending && !item.blocked || item.restartRequired);
  };

  let permissionRead = 0;
  let permissionApplied = 0;
  async function watchPermissions() {
    const read = ++permissionRead;
    const restartPoll = agentRestartFinished ? agentRestart : 0;
    let freshForRestart = false;
    try {
      const mac = permissions.some((item) => permissionTexts[item.id] && item.system !== "gnome");
      const [next, latest] = await Promise.all([
        UIService.WatchPermissions(),
        mac ? UIService.Snapshot() : Promise.resolve(snapshot),
      ]);
      if (read <= permissionApplied) return;
      permissionApplied = read;
      freshForRestart = restartPoll !== 0 && restartPoll === agentRestart && agentRestartFinished;
      const changed = JSON.stringify(next ?? []) !== JSON.stringify(permissions) || latest.serviceRunning !== snapshot.serviceRunning || latest.connectionPending !== snapshot.connectionPending;
      snapshot = latest;
      permissions = next ?? [];
      showPermissionDot();
      // Only a real change redraws, so that a button keeps its focus.
      if (changed && selectedTab === "permissions") renderPermissions();
    } catch (error) {
      console.error("watch permissions", error);
    }
    if (read >= permissionApplied && selectedTab === "permissions") followRestart(freshForRestart);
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
      if (!await confirmed(t("Log out this Dotway profile? The Agent will stop and this device will need a new enrollment before reconnecting."), t("Log out"), t("Cancel"))) return;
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
  showPermissionDot();
  renderTab();
}
