package accounts

const styleTemplate = `{{define "style"}}    :root {
      color-scheme: light dark;
      --background: #f5f7fb;
      --surface: #ffffff;
      --text: #172033;
      --muted: #667085;
      --border: #e3e8f0;
      --accent: #2563eb;
      --warn: #b45309;
      --button: #2563eb;
      --button-hover: #1d4ed8;
      --quote: #eff6ff;
      --shadow: 0 12px 32px rgba(15, 23, 42, .08);
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --background: #0d1117;
        --surface: #161b22;
        --text: #e6edf3;
        --muted: #9da7b3;
        --border: #30363d;
        --accent: #79c0ff;
        --warn: #f0b429;
        --quote: #111d2e;
        --shadow: none;
      }
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      background: var(--background);
      color: var(--text);
      font: 16px/1.7 -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif;
    }
    main {
      width: min(1040px, calc(100% - 32px));
      margin: 32px auto;
      padding: 28px 32px;
      border: 1px solid var(--border);
      border-radius: 16px;
      background: var(--surface);
      box-shadow: var(--shadow);
    }
    nav { display: flex; justify-content: flex-end; gap: 10px; margin-bottom: 12px; }
    nav a {
      padding: 5px 11px;
      border: 1px solid var(--border);
      border-radius: 8px;
      color: var(--accent);
      text-decoration: none;
      font-size: 14px;
    }
    nav a:hover { background: var(--quote); }
    h1 { margin: 0 0 6px; font-size: clamp(26px, 5vw, 36px); line-height: 1.25; }
    nav a.primary, button {
      border: 1px solid var(--button);
      background: var(--button);
      color: #ffffff;
    }
    nav a.primary:hover, button:hover { background: var(--button-hover); }
    button { padding: 9px 20px; border-radius: 8px; font: inherit; font-weight: 600; cursor: pointer; }
    a:focus-visible, button:focus-visible, input:focus-visible, textarea:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
    article a, ol a, .actions a { color: var(--accent); }
    h2 { margin: 32px 0 12px; font-size: 20px; line-height: 1.4; }
    ol { padding-left: 22px; }
    li { margin: 8px 0; }
    .spaced { margin-top: 20px; }
    .stack { display: grid; gap: 10px; max-width: 640px; justify-items: start; }
    .stack input[type="text"], .stack input[type="password"], .stack textarea {
      width: 100%;
      padding: 9px 12px;
      border: 1px solid var(--border);
      border-radius: 8px;
      background: var(--background);
      color: var(--text);
      font: inherit;
    }
    .stack textarea { font-size: 14px; overflow-wrap: anywhere; resize: vertical; }
    .actions { display: inline-flex; gap: 14px; align-items: center; }
    button.secondary { padding: 3px 10px; border-color: var(--border); background: none; color: var(--accent); font-size: 14px; font-weight: 500; }
    button.secondary:hover { background: var(--quote); }
    .notice { margin: 16px 0; padding: 10px 14px; border-radius: 8px; background: var(--quote); }
    .consent { display: flex; gap: 8px; align-items: baseline; margin: 20px 0 16px; }
    .pick { display: inline-flex; gap: 8px; align-items: baseline; }
    button.invert { padding: 0 8px; border-color: var(--border); background: none; color: var(--accent); font-size: 13px; font-weight: 500; }
    button.invert:hover { background: var(--quote); }
    .wrap { white-space: normal; overflow-wrap: anywhere; }
    .muted { color: var(--muted); font-size: 14px; }
    .warn { color: var(--warn); font-weight: 600; }
    dl { display: flex; flex-wrap: wrap; gap: 12px 40px; margin: 20px 0 24px; }
    dt { color: var(--muted); font-size: 14px; }
    dd { margin: 0; font-size: 24px; font-weight: 700; line-height: 1.4; }
    dd small { display: block; color: var(--muted); font-size: 13px; font-weight: 400; }
    table { width: 100%; border-collapse: collapse; font-variant-numeric: tabular-nums; }
    th, td { padding: 10px 12px; border-bottom: 1px solid var(--border); text-align: left; white-space: nowrap; }
    th { color: var(--muted); font-size: 14px; font-weight: 500; }
    td:first-child { font-weight: 600; white-space: normal; overflow-wrap: anywhere; }
    .amount { text-align: right; }
    @media (max-width: 760px) {
      main { width: 100%; margin: 0; padding: 20px; border: 0; border-radius: 0; box-shadow: none; }
      thead, .selectable th:not(:first-child) { display: none; }
      .selectable thead, .selectable th { display: block; }
      .selectable th { padding: 0; border: 0; }
      table, tbody, tr, td { display: block; }
      tr { padding: 12px 0; border-bottom: 1px solid var(--border); }
      td, .amount { display: flex; justify-content: space-between; gap: 16px; padding: 3px 0; border: 0; text-align: right; }
      td::before { content: attr(data-label); color: var(--muted); font-weight: 400; text-align: left; }
      td:first-child::before { content: none; }
    }
{{end}}`
