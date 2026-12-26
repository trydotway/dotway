'use strict';

const messages = {
  en: {
    unsupported: 'Dotway does not run on %s. It runs on Windows, macOS and Linux, x64 and arm64.',
    missing: 'npm did not install %s. This happens with --omit=optional or a lock file from another computer. Run: %s',
    cannotStart: '%s could not start: %s',
    available: 'Dotway %s is available, you have %s',
    updating: 'Updating Dotway to %s…',
    otherInstall: 'This copy was not installed with npm install -g. To update, run: %s',
    npmFailed: 'npm could not install the update, and nothing else was changed. If it needs more rights, run %s as an administrator, then %s.'
  },
  vi: {
    unsupported: 'Dotway không chạy trên %s. Dotway chạy trên Windows, macOS và Linux, x64 và arm64.',
    missing: 'npm chưa cài %s. Lỗi này xảy ra khi dùng --omit=optional hoặc tệp lock từ máy khác. Hãy chạy: %s',
    cannotStart: 'Không khởi động được %s: %s',
    available: 'Đã có Dotway %s, bạn đang dùng %s',
    updating: 'Đang nâng cấp Dotway lên %s…',
    otherInstall: 'Bản này không được cài bằng npm install -g. Để cập nhật, hãy chạy: %s',
    npmFailed: 'npm không cài được bản cập nhật và chưa có gì khác thay đổi. Nếu cần thêm quyền, hãy chạy %s với quyền quản trị, rồi %s.'
  }
};

function language(env = process.env, system = () => Intl.DateTimeFormat().resolvedOptions().locale) {
  for (const key of ['DOTWAY_LANG', 'LC_ALL', 'LC_MESSAGES', 'LANG']) {
    const value = String(env[key] || '').trim().toLowerCase();
    if (!value || value === 'c' || value === 'posix' || value.startsWith('c.')) continue;
    return /^vi([_.-]|$)/.test(value) ? 'vi' : 'en';
  }
  let locale = '';
  try {
    locale = String(system()).toLowerCase();
  } catch {}
  return /^vi([_.-]|$)/.test(locale) ? 'vi' : 'en';
}

function text(key, ...values) {
  return messages[language()][key].replace(/%s/g, () => String(values.shift()));
}

module.exports = { language, messages, text };
