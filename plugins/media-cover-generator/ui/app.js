(function () {
  'use strict';

  /* =========================================================================
   * MediaCoverGenerator iframe UI
   * - One iframe, two views: 配置（运行设置/封面样式/动态封面/缓存与历史分页） / 数据统计（全屏）（Neo 容器适配）
   * - Transport: official window.mpPluginBridge (Bridge v2 / v1 auto negotiation)
   * - All proxy paths are relative to the plugin proxy root (no leading API prefix)
   * ========================================================================= */

  var bridge = window.mpPluginBridge || window.mpBridge || null;
  var raf = typeof window.requestAnimationFrame === 'function'
    ? window.requestAnimationFrame.bind(window)
    : function (cb) { return window.setTimeout(cb, 16); };

  var HISTORY_PAGE_SIZE = 6;
  var HISTORY_SCROLL_THRESHOLD = 180;
  var PREVIEW_POLL_MS = 1000;
  var PREVIEW_TIMEOUT_MS = 900000;
  var GENERATE_TIMEOUT_MS = 900000;
  var DYNAMIC_SAMPLE_ERROR = '动态样例加载失败，可点击“预览当前设置”重试';
  var HISTORY_DELETE_CONFIRM = '仅删除本地历史文件和对应记录，不影响媒体服务器当前封面。此操作不可撤销。';
  var HISTORY_APPLY_CONFIRM = '将替换该历史封面所属媒体库的当前封面。';

  var STYLES = [
    { value: 'single', label: '焦点单图', note: '背景虚化，右侧突出主海报', thumb: './assets/thumbs/thumb-sample-single.jpg' },
    { value: 'multi', label: '多图拼贴', note: '多张剧照组合，适合综合媒体库', thumb: './assets/thumbs/thumb-sample-multi.jpg' },
    { value: 'poster', label: '海报长廊', note: '竖版海报横向陈列，收藏感更强', thumb: './assets/thumbs/thumb-sample-poster.jpg' },
    { value: 'animated', label: '动态轮播', note: '真实动态样例，图片会渐变切换', thumb: './assets/thumbs/thumb-sample-poster.jpg' },
    { value: 'animated_diagonal', label: '动态斜向海报墙', note: '右侧海报循环移动，标题和背景保持固定', thumb: './assets/thumbs/thumb-sample-diagonal.jpg' },
    { value: 'animated_wedge', label: '动态斜切轮播', note: '标题固定，大图淡入淡出，背景随图片色调变化', thumb: './assets/thumbs/thumb-sample-wedge.jpg' },
    { value: 'diagonal', label: '斜向画廊', note: '左侧留白，右侧倾斜圆角海报墙', thumb: './assets/thumbs/thumb-sample-diagonal.jpg' },
    { value: 'echo', label: '扇形叠影', note: '清晰主图搭配渐隐虚化叠影', thumb: './assets/thumbs/thumb-sample-echo.jpg' },
    { value: 'wedge', label: '斜切大图', note: '磨砂留白与整幅画面斜向分隔', thumb: './assets/thumbs/thumb-sample-wedge.jpg' },
    { value: 'duo', label: '留白双海报', note: '独立标题区，双海报错位陈列', thumb: './assets/thumbs/thumb-sample-duo.jpg' },
    { value: 'stack', label: '扇形叠卡', note: '三张海报旋转层叠，保留原色', thumb: './assets/thumbs/thumb-sample-stack.jpg' },
    { value: 'editorial', label: '杂志拼版', note: '窄标题栏、主海报与双图侧栏', thumb: './assets/thumbs/thumb-sample-editorial.jpg' },
    { value: 'panorama', label: '胶片横窗', note: '三幅横图，下方独立标题区', thumb: './assets/thumbs/thumb-sample-panorama.jpg' },
    { value: 'cinema', label: '极简巨幕', note: '全幅画面与居中标题，适合横版剧照', thumb: './assets/thumbs/thumb-sample-cinema.jpg' }
  ];
  var VARIANTS = [
    { value: '1', label: '八宫格', note: '八张剧照均匀排列', thumb: './assets/thumbs/thumb-variant-grid.jpg' },
    { value: '2', label: '主次拼贴', note: '一张主图搭配四张副图', thumb: './assets/thumbs/thumb-variant-focus.jpg' },
    { value: '3', label: '左右分镜', note: '两张主图左右并排', thumb: './assets/thumbs/thumb-variant-split.jpg' },
    { value: '4', label: '三联画', note: '三张竖向画面连续排列', thumb: './assets/thumbs/thumb-variant-triptych.jpg' }
  ];
  var HISTORY_STYLE_LABELS = {
    /* 后端历史上报的渲染内部名（静态样式） */
    spotlight: '焦点单图',
    mosaic: '八宫格',
    mosaic_focus: '主次拼贴',
    split: '左右分镜',
    triptych: '三联画',
    filmstrip: '海报长廊',
    /* 上游历史行使用的样式名 */
    diagonal: '斜向画廊',
    animated_diagonal: '动态海报墙',
    animated_wedge: '动态斜切轮播',
    animated: '动态轮播',
    single: '焦点单图',
    poster: '海报长廊',
    multi: '多图拼贴',
    duo: '留白双海报',
    stack: '扇形叠卡',
    editorial: '杂志拼版',
    panorama: '胶片横窗',
    cinema: '极简巨幕',
    echo: '叠影',
    wedge: '斜切'
  };

  var DEFAULTS = {
    enabled: false,
    cron: '',
    trigger_event: '',
    delay: 60,
    dry_run: false,
    max_libraries: 10,
    cover_style_base: 'multi',
    cover_style_variant: '1',
    animation_direction: 'up',
    sort_by: 'Random',
    resolution: '1080p',
    custom_width: 1920,
    custom_height: 1080,
    zh_font_preset: 'wendao',
    en_font_preset: 'emblemaone',
    text_finish: 'shadow',
    background_mode: 'blurred',
    zh_font_size: 170,
    en_font_size: 75,
    source_limit: 8,
    blur_radius: 32,
    background_mix: 80,
    background_light: 35,
    background_grain: 3,
    jpeg_quality: 92,
    background_color: '',
    use_primary: true,
    show_library_title: true,
    show_item_count: false,
    title_config: '',
    animation_format: 'gif',
    animation_colors: '192',
    animation_duration: 6,
    animation_fps: 12,
    animation_resolution: '400x225',
    clean_images: true,
    clean_fonts: false,
    save_recent_covers: true,
    skip_unchanged: true,
    covers_history_limit_per_library: 10,
    covers_page_history_limit: 50
  };
  var VISIBLE_KEYS = Object.keys(DEFAULTS);
  var TARGET_KEYS = ['selected_servers', 'library_targets'];
  var LEGACY_TARGET_KEYS = ['include_libraries', 'server_id', 'library_ids'];

  var dom = {};
  var state = {
    model: {},
    config: {},
    baseline: '',
    loaded: false,
    loadingConfig: false,
    dirty: false,
    saving: false,
    generating: false,
    generatingStartedAt: 0,
    generatingTimer: 0,
    tab: 'data',
    subTab: 'run',
    disposed: false,
    previewRendering: false,
    previewError: '',
    generated: null,
    animationSamples: {},
    animationRequested: {},
    remembered: { 'static': 'multi', dynamic: 'animated' },
    visited: { 'static': true, dynamic: false },
    ownedUrls: Object.create(null),
    bigPreview: null,
    previewRequestSeq: 0,
    toastTimer: 0,
    toastHideTimer: 0,
    heightRaf: 0,
    menuSpacerRaf: 0,
    confirmState: null,
    acting: false
  };
  var target = {
    servers: [],
    libraries: [],
    loading: false,
    error: '',
    menu: '',
    seq: 0
  };
  var history = {
    loaded: false,
    stale: true,
    busy: false,
    error: '',
    rows: [],
    limit: 50,
    counts: {},
    server: '',
    library: '',
    kind: '',
    status: '',
    shown: HISTORY_PAGE_SIZE,
    batch: false,
    selected: [],
    urls: Object.create(null),
    fetching: Object.create(null),
    thumbVersion: 0,
    loadSeq: 0,
    observer: null,
    menuRowId: '',
    previewUrl: '',
    previewSeq: 0
  };

  /* ============================ small utilities ============================ */

  function hasOwn(obj, key) {
    return Object.prototype.hasOwnProperty.call(obj, key);
  }

  function isNil(value) {
    return value === undefined || value === null;
  }

  function sleep(ms) {
    return new Promise(function (resolve) {
      window.setTimeout(resolve, ms);
    });
  }

  function toPositiveInt(value) {
    var n = Number(value);
    return isFinite(n) && n > 0 ? Math.floor(n) : 0;
  }

  function toCount(value) {
    var n = Number(value);
    return isFinite(n) && n >= 0 ? Math.floor(n) : 0;
  }

  function escapeHtml(value) {
    return String(value === undefined || value === null ? '' : value).replace(/[&<>"']/g, function (ch) {
      if (ch === '&') return '&amp;';
      if (ch === '<') return '&lt;';
      if (ch === '>') return '&gt;';
      if (ch === '"') return '&quot;';
      return '&#39;';
    });
  }

  function iconHtml(name) {
    return '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><use href="#icon-' + name + '"></use></svg>';
  }

  function errorText(error, fallback) {
    var msg = '';
    if (error && typeof error.message === 'string') msg = error.message.trim();
    else if (typeof error === 'string') msg = error.trim();
    if (!msg) msg = fallback || '';
    if (/bridge request timeout/i.test(msg)) msg = '请求超时，请稍后重试';
    else if (/mpPluginBridge has been destroyed|mpPluginBridge destroyed/i.test(msg)) msg = '连接已断开，请重新加载页面';
    return msg;
  }

  function headerValue(headers, name) {
    if (!headers || typeof headers !== 'object') return '';
    var wanted = String(name).toLowerCase();
    var keys = Object.keys(headers);
    for (var i = 0; i < keys.length; i++) {
      if (String(keys[i]).toLowerCase() === wanted) {
        return String(headers[keys[i]] === undefined || headers[keys[i]] === null ? '' : headers[keys[i]]);
      }
    }
    return '';
  }

  function detectMime(bytes) {
    if (!bytes || !bytes.length) return '';
    if (bytes.length >= 3 && bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff) return 'image/jpeg';
    if (bytes.length >= 8 && bytes[0] === 0x89 && bytes[1] === 0x50 && bytes[2] === 0x4e && bytes[3] === 0x47) return 'image/png';
    if (bytes.length >= 6 && bytes[0] === 0x47 && bytes[1] === 0x49 && bytes[2] === 0x46) return 'image/gif';
    if (bytes.length >= 12 && bytes[0] === 0x52 && bytes[1] === 0x49 && bytes[2] === 0x46 && bytes[3] === 0x46
      && bytes[8] === 0x57 && bytes[9] === 0x45 && bytes[10] === 0x42 && bytes[11] === 0x50) return 'image/webp';
    return '';
  }

  function findStyle(value) {
    for (var i = 0; i < STYLES.length; i++) if (STYLES[i].value === value) return STYLES[i];
    return null;
  }

  function findVariant(value) {
    for (var i = 0; i < VARIANTS.length; i++) if (VARIANTS[i].value === value) return VARIANTS[i];
    return null;
  }

  function isAnimatedStyle(style) {
    return style === 'animated' || style === 'animated_diagonal' || style === 'animated_wedge';
  }

  /* ============================ bridge transport ============================ */

  function bridgeFetch(path, init) {
    if (!bridge || typeof bridge.fetch !== 'function') {
      return Promise.reject(new Error('插件桥接未就绪，请重新加载页面'));
    }
    try {
      return Promise.resolve(bridge.fetch(path, init || {}));
    } catch (err) {
      return Promise.reject(err);
    }
  }

  async function extractResponseError(res) {
    var fallback = '请求失败' + (res && res.status ? '（HTTP ' + res.status + '）' : '');
    if (!res) return fallback;
    try {
      var text = await res.text();
      if (text) {
        try {
          var payload = JSON.parse(text);
          if (payload && typeof payload === 'object') {
            if (payload.message) return String(payload.message);
            if (payload.error) return String(payload.error);
          }
        } catch (parseErr) {
          if (text.length < 300) return text;
        }
      }
    } catch (readErr) { /* ignore */ }
    return fallback;
  }

  async function requestEnvelope(path, init) {
    var res = await bridgeFetch(path, init || {});
    if (!res || !res.ok) throw new Error(await extractResponseError(res));
    var text = await res.text();
    var payload;
    try {
      payload = JSON.parse(text);
    } catch (parseErr) {
      throw new Error('接口返回格式异常');
    }
    if (!payload || typeof payload !== 'object') throw new Error('接口返回格式异常');
    if (payload.success === false) throw new Error(payload.message || '请求失败');
    return payload;
  }

  async function requestJSON(path, init) {
    var envelope = await requestEnvelope(path, init || {});
    return envelope ? envelope.data : undefined;
  }

  async function fetchImageBlob(path, init) {
    var res = await bridgeFetch(path, init || {});
    if (!res || !res.ok) throw new Error(await extractResponseError(res));
    var buffer = await res.arrayBuffer();
    var bytes = new Uint8Array(buffer || new ArrayBuffer(0));
    if (!bytes.length) throw new Error('图片数据为空');
    /* Binary endpoints return {success:false,message} JSON on failure. Check the
       payload itself before trusting the image content type. */
    if (bytes[0] === 0x7b) {
      var parsed = null;
      try {
        parsed = JSON.parse(new TextDecoder().decode(bytes));
      } catch (parseErr) { parsed = null; }
      if (parsed && typeof parsed === 'object') {
        if (parsed.success === false) throw new Error(parsed.message || '图片加载失败');
        throw new Error('图片数据异常');
      }
    }
    var contentType = headerValue(res.headers, 'content-type').split(';')[0].trim().toLowerCase();
    if (contentType === 'application/json' || contentType === 'text/json' || contentType === 'text/plain' || contentType === 'text/html') {
      var message = '图片数据异常';
      try {
        var payload = JSON.parse(new TextDecoder().decode(bytes));
        if (payload && payload.message) message = String(payload.message);
      } catch (parseErr2) { /* ignore */ }
      throw new Error(message);
    }
    if (!contentType || contentType.indexOf('image/') !== 0) {
      contentType = detectMime(bytes) || 'image/jpeg';
    }
    return new Blob([bytes], { type: contentType });
  }

  function ownUrl(blob) {
    var url = URL.createObjectURL(blob);
    state.ownedUrls[url] = true;
    return url;
  }

  function dropUrl(url) {
    if (!url) return;
    try { URL.revokeObjectURL(url); } catch (err) { /* ignore */ }
    delete state.ownedUrls[url];
  }

  function releaseUnusedUrls() {
    var keep = Object.create(null);
    if (state.generated && state.generated.image) keep[state.generated.image] = true;
    Object.keys(state.animationSamples).forEach(function (key) {
      var sample = state.animationSamples[key];
      if (sample && sample.image) keep[sample.image] = true;
    });
    if (state.bigPreview && state.bigPreview.image) keep[state.bigPreview.image] = true;
    Object.keys(state.ownedUrls).forEach(function (url) {
      if (!keep[url]) dropUrl(url);
    });
  }

  function releaseAllOwnedUrls() {
    Object.keys(state.ownedUrls).forEach(function (url) {
      try { URL.revokeObjectURL(url); } catch (err) { /* ignore */ }
    });
    state.ownedUrls = Object.create(null);
  }

  function decodeBlob(blob) {
    return new Promise(function (resolve, reject) {
      var url = ownUrl(blob);
      var probe = new Image();
      probe.onload = function () {
        var width = probe.naturalWidth || 0;
        var height = probe.naturalHeight || 0;
        if (!width || !height) {
          dropUrl(url);
          reject(new Error('图片解码失败'));
          return;
        }
        resolve({ image: url, width: width, height: height });
      };
      probe.onerror = function () {
        dropUrl(url);
        reject(new Error('图片解码失败'));
      };
      probe.src = url;
    });
  }

  /* ============================ height reporting ============================ */

  function isMobileConfigView() {
    return state.tab !== 'data' && !!(window.matchMedia && window.matchMedia('(max-width: 760px)').matches);
  }

  function syncPanelLockClass() {
    var locked = !isMobileConfigView();
    document.documentElement.classList.toggle('is-panel-locked', locked);
  }

  function reportHeight() {
    if (state.disposed) return;
    if (bridge && typeof bridge.reportHeight === 'function') {
      try {
        if (isMobileConfigView()) {
          // 手机配置页为整页自然流：上报表单与底部操作区的真实下缘（含下拉菜单占位块），不带内部滚动留白。
          var inner = document.getElementById('app-inner');
          var bottom = inner ? inner.getBoundingClientRect().bottom : 0;
          var spacerH = dom.menuSpacer ? (parseFloat(dom.menuSpacer.style.height) || 0) : 0;
          var h = Math.ceil(Math.max(bottom + spacerH, 0));
          bridge.reportHeight(Math.max(360, h));
          return;
        }
        // 桌面配置页与数据统计页为面板内全屏锁定：显式上报面板可用高度，
        // 避免内部滚动容器/绝对定位菜单把 documentElement.scrollHeight 撑大导致宿主 iframe 拉高露白。
        var avail = 0;
        var raw = window.getComputedStyle(document.documentElement).getPropertyValue('--mp-panel-available-height');
        var m = String(raw || '').trim().match(/^([\d.]+)px$/i);
        if (m) avail = parseFloat(m[1]);
        if (!(avail > 0)) avail = window.innerHeight || 0;
        if (avail > 0) bridge.reportHeight(Math.ceil(avail));
        else bridge.reportHeight();
      } catch (err) { /* ignore */ }
    }
  }

  function scheduleHeight() {
    if (state.disposed) return;
    if (!state.heightRaf) {
      state.heightRaf = raf(function () {
        state.heightRaf = 0;
        reportHeight();
      });
    }
    // 桥内部 ResizeObserver 在视口尺寸变化后会用无参 measureHeight() 上报（其下限为当前视口高度），
    // 与显式上报异步竞争形成“棘轮”。布局稳定后复核一次精确高度，使最终生效值与内容/面板高度一致收敛。
    window.clearTimeout(state.heightSettleTimer);
    state.heightSettleTimer = window.setTimeout(function () {
      state.heightSettleTimer = null;
      if (!state.disposed) reportHeight();
    }, 90);
  }

  /* ============================ notifications ============================ */

  function showLocalToast(tone, title, detail) {
    if (!dom.toast) return;
    window.clearTimeout(state.toastTimer);
    window.clearTimeout(state.toastHideTimer);
    dom.toastTitle.textContent = title;
    dom.toastDetail.textContent = detail || '';
    dom.toastDetail.hidden = !detail;
    dom.toast.className = 'toast tone-' + tone;
    dom.toast.setAttribute('aria-live', tone === 'error' ? 'assertive' : 'polite');
    dom.toast.hidden = false;
    raf(function () { dom.toast.classList.add('is-visible'); });
    state.toastTimer = window.setTimeout(function () {
      dom.toast.classList.remove('is-visible');
      state.toastHideTimer = window.setTimeout(function () {
        dom.toast.hidden = true;
      }, 220);
    }, 4200);
  }

  function notify(opts) {
    opts = opts || {};
    var tone = opts.tone === 'success' || opts.tone === 'warning' || opts.tone === 'error' ? opts.tone : 'info';
    var title = isNil(opts.title) ? '' : String(opts.title);
    var detail = isNil(opts.detail) ? '' : String(opts.detail);
    if (!title) return;
    if (bridge && bridge.toast) {
      var toastApi = bridge.toast;
      var fn = toastApi[tone];
      if (typeof fn === 'function') {
        try {
          var request = fn.call(toastApi, title, detail || undefined);
          if (request && typeof request.then === 'function') {
            request.then(function () { /* host toast shown */ }, function () {
              showLocalToast(tone, title, detail);
            });
            return;
          }
        } catch (err) { /* fall through to local toast */ }
      }
    }
    showLocalToast(tone, title, detail);
  }

  /* ============================ form model helpers ============================ */

  function numberValue(key, fallback) {
    var value = state.model[key];
    if (isNil(value) || value === '') return fallback;
    var n = Number(value);
    return isFinite(n) ? n : fallback;
  }

  function stringValue(key, fallback) {
    var value = state.model[key];
    if (isNil(value)) return fallback;
    return String(value);
  }

  function selectValue(key, fallback) {
    var value = state.model[key];
    if (isNil(value) || value === '') return fallback;
    return String(value);
  }

  function boolValue(key, fallback) {
    var value = state.model[key];
    if (isNil(value)) return fallback;
    return Boolean(value);
  }

  function currentStyle() { return selectValue('cover_style_base', 'multi'); }
  function currentVariant() {
    var value = selectValue('cover_style_variant', '1');
    return findVariant(value) ? value : '1';
  }
  function currentDirection() {
    var value = selectValue('animation_direction', 'up');
    return value === 'down' || value === 'alternate' ? value : 'up';
  }
  function currentMode() { return isAnimatedStyle(currentStyle()) ? 'dynamic' : 'static'; }
  function hasBackground() {
    var style = currentStyle();
    return style !== 'multi' && style !== 'cinema';
  }
  function backgroundMode() { return selectValue('background_mode', 'blurred'); }
  function resolutionValue() { return selectValue('resolution', '1080p'); }
  function triggerValue() { return stringValue('trigger_event', '').trim(); }

  function normalizeValue(value, defaultValue) {
    if (defaultValue === undefined) return value;
    if (typeof defaultValue === 'boolean') {
      if (isNil(value) || value === '') return defaultValue;
      if (typeof value === 'string') {
        var lower = value.trim().toLowerCase();
        if (lower === 'true' || lower === '1') return true;
        if (lower === 'false' || lower === '0') return false;
      }
      return Boolean(value);
    }
    if (typeof defaultValue === 'number') {
      if (isNil(value) || value === '') return defaultValue;
      var n = Number(value);
      return isFinite(n) ? n : defaultValue;
    }
    if (typeof defaultValue === 'string') {
      if (isNil(value)) return defaultValue;
      return String(value);
    }
    return value;
  }

  function modelFromConfig(config) {
    var model = {};
    if (config && typeof config === 'object') {
      VISIBLE_KEYS.forEach(function (key) {
        if (hasOwn(config, key) && !isNil(config[key])) model[key] = config[key];
      });
      TARGET_KEYS.concat(LEGACY_TARGET_KEYS).forEach(function (key) {
        if (hasOwn(config, key) && !isNil(config[key])) {
          model[key] = Array.isArray(config[key]) ? config[key].slice() : config[key];
        }
      });
    }
    VISIBLE_KEYS.forEach(function (key) {
      model[key] = normalizeValue(model[key], DEFAULTS[key]);
    });
    return model;
  }

  function cloneValue(value) {
    return Array.isArray(value) ? value.slice() : value;
  }

  function buildConfig() {
    var payload = {};
    var source = state.config && typeof state.config === 'object' ? state.config : {};
    Object.keys(source).forEach(function (key) {
      payload[key] = source[key];
    });
    VISIBLE_KEYS.forEach(function (key) {
      payload[key] = state.model[key];
    });
    TARGET_KEYS.concat(LEGACY_TARGET_KEYS).forEach(function (key) {
      if (hasOwn(state.model, key)) payload[key] = cloneValue(state.model[key]);
    });
    return payload;
  }

  function mergeSavedConfig(payload, returned) {
    var merged = {};
    Object.keys(payload).forEach(function (key) { merged[key] = payload[key]; });
    if (returned && typeof returned === 'object') {
      Object.keys(returned).forEach(function (key) {
        if (returned[key] !== undefined) merged[key] = returned[key];
      });
    }
    return merged;
  }

  function currentSignature() {
    return JSON.stringify(buildConfig());
  }

  function initRemembered(style) {
    var animated = isAnimatedStyle(style);
    state.remembered = {
      'static': animated
        ? (style === 'animated_wedge' ? 'wedge' : style === 'animated_diagonal' ? 'diagonal' : 'poster')
        : style,
      dynamic: animated
        ? style
        : (style === 'wedge' ? 'animated_wedge' : style === 'diagonal' ? 'animated_diagonal' : 'animated')
    };
    state.visited = { 'static': !animated, dynamic: animated };
  }

  function mapToDynamic(style) {
    if (style === 'wedge') return 'animated_wedge';
    if (style === 'diagonal') return 'animated_diagonal';
    return 'animated';
  }

  function mapToStatic(style) {
    if (style === 'animated_wedge') return 'wedge';
    if (style === 'animated_diagonal') return 'diagonal';
    return 'poster';
  }

  function updateDirty() {
    var dirty = false;
    if (state.loaded) {
      try { dirty = JSON.stringify(buildConfig()) !== state.baseline; } catch (err) { dirty = false; }
    }
    state.dirty = dirty;
    if (dom.dirtyHint) dom.dirtyHint.hidden = !dirty;
  }

  function setActionMessage(text, tone) {
    if (!dom.actionMessage) return;
    dom.actionMessage.textContent = text || '';
    dom.actionMessage.hidden = !text;
    dom.actionMessage.className = 'action-message tone-' + (tone || 'info');
    dom.actionMessage.setAttribute('role', tone === 'error' || tone === 'warning' ? 'alert' : 'status');
  }

  function clearActionMessage() {
    if (!dom.actionMessage) return;
    dom.actionMessage.hidden = true;
    dom.actionMessage.textContent = '';
  }

  function clearActionMessageOnEdit() {
    if (dom.actionMessage && !dom.actionMessage.hidden) clearActionMessage();
  }

  function setFormInert(inert) {
    if (!dom.configForm) return;
    if (inert) dom.configForm.setAttribute('inert', ''); else dom.configForm.removeAttribute('inert');
    try { dom.configForm.inert = !!inert; } catch (err) { /* ignore */ }
    dom.configForm.classList.toggle('is-inert', !!inert);
  }

  function fillStyleOptions(mode, selected) {
    var list = STYLES.filter(function (item) {
      return isAnimatedStyle(item.value) === (mode === 'dynamic');
    });
    dom.styleSelect.textContent = '';
    list.forEach(function (item) {
      var option = document.createElement('option');
      option.value = item.value;
      option.textContent = item.label;
      dom.styleSelect.appendChild(option);
    });
    var valid = list.some(function (item) { return item.value === selected; });
    dom.styleSelect.value = valid ? selected : '';
    return valid;
  }

  function syncFieldState(control) {
    if (!control || !control.closest) return;
    var field = control.closest('.field');
    if (!field) return;
    var value = control.value;
    field.classList.toggle('has-value', value !== undefined && value !== null && String(value) !== '');
  }

  function renderFormValues() {
    dom.controls.forEach(function (control) {
      var key = control.getAttribute('data-model');
      var type = control.getAttribute('data-type');
      if (type === 'boolean') {
        control.checked = boolValue(key, DEFAULTS[key]);
      } else if (type === 'number') {
        control.value = String(numberValue(key, DEFAULTS[key]));
      } else if (type === 'select') {
        var desired = selectValue(key, DEFAULTS[key] === undefined ? '' : DEFAULTS[key]);
        control.value = desired;
        if (control.value !== desired) control.value = '';
      } else {
        control.value = stringValue(key, DEFAULTS[key] === undefined ? '' : DEFAULTS[key]);
      }
      syncFieldState(control);
    });
    dom.modeSelect.value = currentMode();
    fillStyleOptions(currentMode(), currentStyle());
    dom.variantSelect.value = currentVariant();
    dom.directionSelect.value = currentDirection();
    syncFieldState(dom.triggerEvent);
    applyConditions();
  }

  function applyConditions() {
    var mode = currentMode();
    var style = currentStyle();
    var bg = hasBackground();
    var bgMode = backgroundMode();
    var custom = resolutionValue() === 'custom';
    var cond = {
      'static': mode === 'static',
      'dynamic': mode === 'dynamic',
      'custom': custom,
      'bg': bg,
      'blurred': bgMode === 'blurred',
      'not-solid': bgMode !== 'solid',
      'style-multi': style === 'multi',
      'style-animated-diagonal': style === 'animated_diagonal'
    };
    dom.condFields.forEach(function (el) {
      var tokens = (el.getAttribute('data-cond') || '').split(/\s+/).filter(Boolean);
      var show = tokens.every(function (token) { return !!cond[token]; });
      el.hidden = !show;
    });
    var hasTrigger = triggerValue() !== '';
    dom.delayInput.disabled = !hasTrigger;
    var delayField = dom.delayInput.closest('.field');
    if (delayField) delayField.classList.toggle('is-disabled', !hasTrigger);
    dom.triggerClear.hidden = !hasTrigger;
    var triggerField = dom.triggerClear.closest('.field');
    if (triggerField) triggerField.classList.toggle('has-value', hasTrigger);
  }

  function afterModelChange(key) {
    if (key === 'cover_style_base' || key === 'cover_style_variant') state.previewError = '';
    invalidateGeneratedIfStale();
    applyConditions();
    refreshSampleUI();
    updateDirty();
    clearActionMessageOnEdit();
    updateActionButtons();
    if (key === 'cover_style_base') ensureAnimationSample(currentStyle());
    scheduleHeight();
  }

  function onModeChange(targetMode) {
    if (targetMode !== 'static' && targetMode !== 'dynamic') return;
    var mode = currentMode();
    if (targetMode === mode) {
      dom.modeSelect.value = mode;
      return;
    }
    var previousStyle = currentStyle();
    state.remembered[mode] = previousStyle;
    state.visited[mode] = true;
    var nextStyle = state.visited[targetMode] ? state.remembered[targetMode] : '';
    if (!nextStyle || isAnimatedStyle(nextStyle) !== (targetMode === 'dynamic')) {
      /* 首次进入另一模式时按当前样式映射（wedge↔animated_wedge、diagonal↔animated_diagonal）。 */
      nextStyle = targetMode === 'dynamic' ? mapToDynamic(previousStyle) : mapToStatic(previousStyle);
    }
    state.model.cover_style_base = nextStyle;
    state.remembered[targetMode] = nextStyle;
    state.visited[targetMode] = true;
    state.previewError = '';
    dom.modeSelect.value = targetMode;
    fillStyleOptions(targetMode, nextStyle);
    invalidateGeneratedIfStale();
    applyConditions();
    refreshSampleUI();
    updateDirty();
    clearActionMessageOnEdit();
    updateActionButtons();
    ensureAnimationSample(nextStyle);
    scheduleHeight();
  }

  /* ============================ sample / preview ============================ */

  function selectedSample() {
    var style = currentStyle();
    if (style === 'multi') {
      var variant = findVariant(currentVariant()) || VARIANTS[0];
      return {
        value: variant.value,
        label: variant.label,
        note: variant.note,
        image: variant.thumb,
        styleValue: 'multi',
        variantValue: variant.value
      };
    }
    var base = findStyle(style) || STYLES[0];
    var animation = state.animationSamples[style];
    if (animation) {
      return {
        value: style,
        label: base.label,
        note: base.note,
        image: animation.image,
        width: animation.width,
        height: animation.height,
        styleValue: style
      };
    }
    return {
      value: style,
      label: base.label,
      note: base.note,
      image: base.thumb,
      styleValue: style
    };
  }

  function activeSample() {
    var sample = selectedSample();
    if (state.generated && state.generated.signature === currentSignature()) {
      return {
        value: sample.value,
        label: sample.label,
        note: sample.note,
        image: state.generated.image,
        width: state.generated.width,
        height: state.generated.height,
        kind: 'current',
        styleValue: sample.styleValue,
        variantValue: sample.variantValue
      };
    }
    return {
      value: sample.value,
      label: sample.label,
      note: sample.note,
      image: sample.image,
      width: sample.width,
      height: sample.height,
      kind: 'sample',
      styleValue: sample.styleValue,
      variantValue: sample.variantValue
    };
  }

  function sampleWidth(sample) {
    if (sample && sample.width) return sample.width;
    var styleValue = sample && (sample.styleValue || sample.value);
    return isAnimatedStyle(styleValue) ? 1280 : 960;
  }

  function sampleHeight(sample) {
    if (sample && sample.height) return sample.height;
    var styleValue = sample && (sample.styleValue || sample.value);
    return isAnimatedStyle(styleValue) ? 720 : 540;
  }

  function updatePreviewButton() {
    if (!dom.previewBtn) return;
    var busy = !state.loaded || state.loadingConfig || state.previewRendering || state.saving || state.generating;
    dom.previewBtn.disabled = busy;
    dom.previewBtn.textContent = state.previewRendering ? '正在生成…' : '预览当前设置';
    dom.previewBtn.setAttribute('aria-busy', state.previewRendering ? 'true' : 'false');
  }

  function refreshSampleUI() {
    if (!dom.sampleImage) return;
    var sample = selectedSample();
    var active = activeSample();
    dom.sampleHeading.textContent = sample.label + ' · 效果预览';
    dom.sampleNote.textContent = sample.note;
    dom.sampleImage.src = active.image;
    dom.sampleImage.alt = sample.label + '成品封面样例';
    dom.sampleImage.width = sampleWidth(active);
    dom.sampleImage.height = sampleHeight(active);
    dom.sampleBadge.textContent = active.width ? '当前设置' : '构图样例';
    dom.sampleButton.setAttribute('aria-label', '放大查看' + sample.label);
    var error = state.previewError || '';
    dom.previewError.textContent = error;
    dom.previewError.hidden = !error;
    dom.previewDialogError.textContent = error;
    dom.previewDialogError.hidden = !error;
    updatePreviewButton();
  }

  function invalidateGeneratedIfStale() {
    if (!state.generated) return;
    if (state.generated.signature !== currentSignature()) {
      state.generated = null;
      releaseUnusedUrls();
    }
  }

  function ensureAnimationSample(style) {
    style = style || currentStyle();
    if (state.disposed || !isAnimatedStyle(style) || state.animationRequested[style]) return;
    state.animationRequested[style] = true;
    (async function () {
      try {
        var blob = await fetchImageBlob('/sample?style=' + encodeURIComponent(style) + '&variant=1', { timeoutMs: 900000 });
        if (state.disposed) return;
        var info = await decodeBlob(blob);
        if (state.disposed) {
          dropUrl(info.image);
          return;
        }
        state.animationSamples[style] = { image: info.image, width: info.width, height: info.height };
        if (state.bigPreview && state.bigPreview.kind === 'sample' && state.bigPreview.styleValue === style && !state.bigPreview.width) {
          state.bigPreview.image = info.image;
          state.bigPreview.width = info.width;
          state.bigPreview.height = info.height;
          syncBigPreviewUI();
        }
        if (style === currentStyle()) {
          if (state.previewError === DYNAMIC_SAMPLE_ERROR) state.previewError = '';
          refreshSampleUI();
        }
        releaseUnusedUrls();
      } catch (err) {
        if (state.disposed) return;
        if (style === currentStyle()) {
          state.previewError = DYNAMIC_SAMPLE_ERROR;
          refreshSampleUI();
        }
      }
    })();
  }

  function syncBigPreviewUI() {
    if (!dom.stylePreviewDialog) return;
    var preview = state.bigPreview;
    if (!preview) return;
    var width = sampleWidth(preview);
    var height = sampleHeight(preview);
    dom.previewDialogTitle.textContent = preview.label || '';
    dom.previewDialogMeta.textContent = width + ' × ' + height + ' · ' + (preview.kind === 'current' ? '当前设置预览' : '插件生成样例');
    dom.previewDialogImage.src = preview.image;
    dom.previewDialogImage.alt = (preview.label || '') + '高清成品封面';
    dom.previewDialogImage.width = width;
    dom.previewDialogImage.height = height;
    dom.previewImageWrap.classList.toggle('actual-size', !!preview.actualSize);
    dom.previewScale.textContent = preview.actualSize ? '适应屏幕' : '原始尺寸';
    dom.previewScale.setAttribute('aria-pressed', preview.actualSize ? 'true' : 'false');
    var error = state.previewError || '';
    dom.previewDialogError.textContent = error;
    dom.previewDialogError.hidden = !error;
  }

  function closeBigPreview() {
    state.previewRequestSeq++;
    state.bigPreview = null;
    if (dom.stylePreviewDialog && dom.stylePreviewDialog.open) dom.stylePreviewDialog.close();
    releaseUnusedUrls();
  }

  function openSamplePreview() {
    closeTargetMenu();
    closeCardMenu();
    var sample = selectedSample();
    var active = activeSample();
    state.previewError = '';
    refreshSampleUI();
    state.previewRequestSeq++;
    var requestId = state.previewRequestSeq;
    state.bigPreview = {
      value: sample.value,
      label: sample.label,
      note: sample.note,
      image: active.image,
      width: active.width,
      height: active.height,
      kind: active.kind === 'current' ? 'current' : 'sample',
      styleValue: sample.styleValue || currentStyle(),
      variantValue: sample.variantValue || currentVariant(),
      actualSize: false
    };
    syncBigPreviewUI();
    if (!dom.stylePreviewDialog.open) dom.stylePreviewDialog.showModal();
    var needsHighResolution = !active.width && !isAnimatedStyle(currentStyle());
    if (!needsHighResolution) return;
    var styleAtOpen = currentStyle();
    var variantAtOpen = currentVariant();
    (async function () {
      try {
        var blob = await fetchImageBlob('/sample?style=' + encodeURIComponent(styleAtOpen) + '&variant=' + encodeURIComponent(variantAtOpen), { timeoutMs: 180000 });
        if (state.disposed || requestId !== state.previewRequestSeq || !dom.stylePreviewDialog.open || !state.bigPreview) return;
        var info = await decodeBlob(blob);
        if (state.disposed || requestId !== state.previewRequestSeq || !dom.stylePreviewDialog.open || !state.bigPreview) {
          dropUrl(info.image);
          return;
        }
        state.bigPreview.image = info.image;
        state.bigPreview.width = info.width;
        state.bigPreview.height = info.height;
        syncBigPreviewUI();
        releaseUnusedUrls();
      } catch (err) {
        if (state.disposed || requestId !== state.previewRequestSeq || !dom.stylePreviewDialog.open) return;
        state.previewError = '高清图加载失败，已保留预览图。' + errorText(err, '请重试');
        refreshSampleUI();
      }
    })();
  }

  async function renderCurrentPreview() {
    if (!state.loaded || state.loadingConfig || state.previewRendering || state.saving || state.generating) return;
    state.previewRendering = true;
    state.previewError = '';
    refreshSampleUI();
    var signature = currentSignature();
    var config = buildConfig();
    try {
      var envelope = await requestEnvelope('/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ config: config, async: true }),
        timeoutMs: 60000
      });
      var data = envelope && envelope.data && typeof envelope.data === 'object' ? envelope.data : {};
      if (data.status !== 'rendering' && data.status !== 'complete') throw new Error('预览任务返回异常');
      var previewId = data.preview_id ? String(data.preview_id) : '';
      var finalData = data;
      var started = Date.now();
      while (finalData.status === 'rendering') {
        if (state.disposed) return;
        if (!previewId) throw new Error('预览任务返回异常');
        if (Date.now() - started > PREVIEW_TIMEOUT_MS) throw new Error('预览等待超时，请稍后重试');
        await sleep(PREVIEW_POLL_MS);
        if (state.disposed) return;
        var polled = await requestEnvelope('/preview_status?id=' + encodeURIComponent(previewId), { timeoutMs: 30000 });
        finalData = polled && polled.data && typeof polled.data === 'object' ? polled.data : {};
        if (finalData.preview_id) previewId = String(finalData.preview_id);
        if (finalData.status === 'complete') break;
        if (finalData.status !== 'rendering') throw new Error('预览任务返回异常');
      }
      if (state.disposed) return;
      if (finalData.status !== 'complete') throw new Error('预览任务返回异常');
      if (!previewId) throw new Error('预览任务返回异常');
      var blob = await fetchImageBlob('/preview_image?id=' + encodeURIComponent(previewId), { timeoutMs: 120000 });
      if (state.disposed) return;
      var info = await decodeBlob(blob);
      if (state.disposed) {
        dropUrl(info.image);
        return;
      }
      var expectedWidth = toPositiveInt(finalData.width);
      var expectedHeight = toPositiveInt(finalData.height);
      if (expectedWidth && expectedHeight && (info.width !== expectedWidth || info.height !== expectedHeight)) {
        dropUrl(info.image);
        throw new Error('图片尺寸校验失败');
      }
      if (signature !== currentSignature()) {
        dropUrl(info.image);
        return;
      }
      state.generated = {
        signature: signature,
        image: info.image,
        width: expectedWidth || info.width,
        height: expectedHeight || info.height
      };
      releaseUnusedUrls();
      refreshSampleUI();
    } catch (err) {
      if (!state.disposed) {
        state.previewError = errorText(err, '生成预览失败，请重试');
        refreshSampleUI();
      }
    } finally {
      state.previewRendering = false;
      if (!state.disposed) {
        refreshSampleUI();
        scheduleHeight();
      }
    }
  }

  /* ============================ target selector ============================ */

  function selectedServersOf(model) {
    var m = model || state.model;
    if (Array.isArray(m.selected_servers)) {
      return m.selected_servers.map(String).filter(function (value) { return value !== ''; });
    }
    if (m.server_id) return [String(m.server_id)];
    return [];
  }

  function selectedLibrariesOf(model) {
    var m = model || state.model;
    if (Array.isArray(m.library_targets)) {
      return m.library_targets.map(String).filter(function (value) { return value !== ''; });
    }
    return [];
  }

  function serverTitle(value) {
    for (var i = 0; i < target.servers.length; i++) if (target.servers[i].value === value) return target.servers[i].title || value;
    return value;
  }

  function libraryItems() {
    var list = target.libraries.slice();
    selectedLibrariesOf().forEach(function (value) {
      if (!list.some(function (item) { return item.value === value; })) {
        list.push({ value: value, title: '待确认媒体库 ' + value });
      }
    });
    return list;
  }

  function libraryTitle(value) {
    var items = libraryItems();
    for (var i = 0; i < items.length; i++) if (items[i].value === value) return items[i].title || value;
    return '待确认媒体库 ' + value;
  }

  function normalizeTargetItems(list) {
    if (!Array.isArray(list)) return [];
    var out = [];
    list.forEach(function (item) {
      if (!item || typeof item !== 'object') return;
      var value = item.value === undefined || item.value === null ? '' : String(item.value);
      if (value === '') return;
      out.push({ value: value, title: item.title === undefined || item.title === null ? value : String(item.title) });
    });
    return out;
  }

  function renderOptionMenu(kind, options, selected, loading, emptyText) {
    var html = '';
    if (loading) html += '<div class="select-status">加载中…</div>';
    if (!options.length) {
      if (!loading) html += '<div class="select-empty">' + escapeHtml(emptyText) + '</div>';
      return html;
    }
    options.forEach(function (item) {
      var on = selected.indexOf(item.value) >= 0;
      html += '<button type="button" class="select-option" role="option" aria-selected="' + (on ? 'true' : 'false') + '" data-option-kind="' + kind + '" data-value="' + escapeHtml(item.value) + '">'
        + '<svg class="icon select-check" viewBox="0 0 24 24" aria-hidden="true"><use href="#icon-check"></use></svg>'
        + '<span class="select-option-label">' + escapeHtml(item.title || item.value) + '</span>'
        + '</button>';
    });
    return html;
  }

  function renderTargets() {
    if (!dom.serverChips) return;
    var selectedServers = selectedServersOf();
    var selectedLibraries = selectedLibrariesOf();
    var serverOptions = target.servers;
    var libOptions = libraryItems();
    if (target.menu === 'libraries' && !selectedServers.length) target.menu = '';

    dom.serverChips.innerHTML = selectedServers.map(function (value) {
      var title = serverTitle(value);
      return '<span class="chip"><span>' + escapeHtml(title) + '</span>'
        + '<button type="button" class="chip-remove" data-chip-remove="servers" data-value="' + escapeHtml(value) + '" aria-label="移除 ' + escapeHtml(title) + '">'
        + iconHtml('close') + '</button></span>';
    }).join('');
    dom.libraryChips.innerHTML = selectedLibraries.map(function (value) {
      var title = libraryTitle(value);
      return '<span class="chip"><span>' + escapeHtml(title) + '</span>'
        + '<button type="button" class="chip-remove" data-chip-remove="libraries" data-value="' + escapeHtml(value) + '" aria-label="移除 ' + escapeHtml(title) + '">'
        + iconHtml('close') + '</button></span>';
    }).join('');

    dom.serverClear.hidden = !selectedServers.length;
    dom.libraryClear.hidden = !selectedLibraries.length;
    dom.serverControl.setAttribute('aria-busy', target.loading ? 'true' : 'false');
    dom.libraryControl.setAttribute('aria-busy', target.loading ? 'true' : 'false');

    var libraryDisabled = !selectedServers.length;
    dom.libraryField.classList.toggle('is-disabled', libraryDisabled);
    dom.libraryControl.setAttribute('aria-disabled', libraryDisabled ? 'true' : 'false');
    dom.libraryControl.tabIndex = libraryDisabled ? -1 : 0;

    dom.serverField.classList.toggle('is-open', target.menu === 'servers');
    dom.libraryField.classList.toggle('is-open', target.menu === 'libraries');
    dom.serverControl.setAttribute('aria-expanded', target.menu === 'servers' ? 'true' : 'false');
    dom.libraryControl.setAttribute('aria-expanded', target.menu === 'libraries' ? 'true' : 'false');
    dom.serverMenu.hidden = target.menu !== 'servers';
    dom.libraryMenu.hidden = target.menu !== 'libraries';

    dom.serverMenu.innerHTML = renderOptionMenu('servers', serverOptions, selectedServers, target.loading, '暂无 Emby 或 Jellyfin 服务器');
    dom.libraryMenu.innerHTML = renderOptionMenu('libraries', libOptions, selectedLibraries, target.loading, '暂无可选择的媒体库');

    dom.targetError.hidden = !target.error;
    dom.targetErrorText.textContent = target.error || '';
    dom.targetRetry.disabled = target.loading;
    adjustTargetMenuSpacerSoon();
  }

  async function loadTargets(ids, migrate) {
    ids = Array.isArray(ids) ? ids.map(String) : [];
    var seq = ++target.seq;
    target.loading = true;
    target.error = '';
    renderTargets();
    try {
      var data = await requestJSON('/targets?servers=' + encodeURIComponent(JSON.stringify(ids)), { timeoutMs: 60000 });
      if (seq !== target.seq || state.disposed) return;
      data = data && typeof data === 'object' ? data : {};
      target.servers = normalizeTargetItems(data.servers);
      target.libraries = normalizeTargetItems(data.libraries);
      target.error = Array.isArray(data.errors) ? data.errors.map(String).filter(Boolean).join('；') : '';
      target.loading = false;
      renderTargets();
      if (migrate) migrateTargets(ids);
    } catch (err) {
      if (seq !== target.seq || state.disposed) return;
      target.loading = false;
      target.error = errorText(err, '媒体服务器读取失败');
      renderTargets();
    }
  }

  function migrateTargets(ids) {
    if (state.model.library_targets !== undefined) return;
    if (ids.length !== 1 || target.error) return;
    var legacy = state.model.include_libraries || state.model.library_ids;
    var selected = Array.isArray(legacy) ? legacy.map(String) : [];
    var targets = [];
    target.libraries.forEach(function (item) {
      var pair = null;
      try { pair = JSON.parse(item.value); } catch (err) { pair = null; }
      if (Array.isArray(pair) && selected.indexOf(String(pair[1])) >= 0) targets.push(item.value);
    });
    if (targets.length !== selected.length) {
      target.error = '部分原有媒体库已失效，请重新确认选择';
      renderTargets();
      return;
    }
    state.model.selected_servers = ids.slice();
    state.model.library_targets = targets;
    invalidateGeneratedIfStale();
    updateDirty();
    clearActionMessageOnEdit();
    renderTargets();
    updateActionButtons();
    scheduleHeight();
  }

  function chooseServers(ids) {
    ids = (Array.isArray(ids) ? ids : []).map(String).filter(function (value) { return value !== ''; });
    var kept = selectedLibrariesOf().filter(function (value) {
      try {
        var pair = JSON.parse(value);
        return Array.isArray(pair) && ids.indexOf(String(pair[0])) >= 0;
      } catch (err) {
        return false;
      }
    });
    state.model.selected_servers = ids;
    state.model.library_targets = kept;
    state.model.include_libraries = [];
    state.model.server_id = '';
    state.model.library_ids = [];
    invalidateGeneratedIfStale();
    updateDirty();
    clearActionMessageOnEdit();
    updateActionButtons();
    loadTargets(ids, false);
  }

  function chooseLibraries(values) {
    state.model.library_targets = (Array.isArray(values) ? values : []).map(String).filter(function (value) { return value !== ''; });
    invalidateGeneratedIfStale();
    updateDirty();
    clearActionMessageOnEdit();
    updateActionButtons();
    renderTargets();
    scheduleHeight();
  }

  function toggleTargetMenu(kind) {
    if (kind === 'libraries' && !selectedServersOf().length) return;
    target.menu = target.menu === kind ? '' : kind;
    if (target.menu) closeCardMenu();
    renderTargets();
    scheduleHeight();
  }

  function closeTargetMenu() {
    if (!target.menu) return;
    target.menu = '';
    renderTargets();
    scheduleHeight();
  }

  function adjustTargetMenuSpacer() {
    var menu = null;
    if (target.menu === 'servers') menu = dom.serverMenu;
    else if (target.menu === 'libraries') menu = dom.libraryMenu;
    var need = 0;
    if (menu && !menu.hidden) {
      var rect = menu.getBoundingClientRect();
      var scrollY = window.pageYOffset || document.documentElement.scrollTop || 0;
      var bodyBottom = Math.max(document.body.scrollHeight || 0, document.documentElement.scrollHeight || 0);
      need = Math.max(0, Math.ceil(rect.bottom + scrollY + 12 - bodyBottom));
    }
    if (dom.menuSpacer) dom.menuSpacer.style.height = need > 0 ? need + 'px' : '0px';
  }

  function adjustTargetMenuSpacerSoon() {
    if (state.menuSpacerRaf) return;
    state.menuSpacerRaf = raf(function () {
      state.menuSpacerRaf = 0;
      adjustTargetMenuSpacer();
      reportHeight();
    });
  }

  function handleTargetOption(option) {
    var kind = option.getAttribute('data-option-kind');
    var value = option.getAttribute('data-value');
    if (kind === 'servers') {
      var selected = selectedServersOf();
      var index = selected.indexOf(value);
      if (index >= 0) selected.splice(index, 1); else selected.push(value);
      chooseServers(selected);
    } else if (kind === 'libraries') {
      var libs = selectedLibrariesOf();
      var idx = libs.indexOf(value);
      if (idx >= 0) libs.splice(idx, 1); else libs.push(value);
      chooseLibraries(libs);
    }
  }

  function onTargetClick(ev) {
    var el = ev.target && ev.target.closest ? ev.target : null;
    if (!el) return;
    var chipBtn = el.closest('[data-chip-remove]');
    if (chipBtn) {
      ev.preventDefault();
      var kind = chipBtn.getAttribute('data-chip-remove');
      var value = chipBtn.getAttribute('data-value');
      if (kind === 'servers') chooseServers(selectedServersOf().filter(function (item) { return item !== value; }));
      else chooseLibraries(selectedLibrariesOf().filter(function (item) { return item !== value; }));
      return;
    }
    var clearBtn = el.closest('.field-clear');
    if (clearBtn && (clearBtn.id === 'server-clear' || clearBtn.id === 'library-clear')) {
      ev.preventDefault();
      if (clearBtn.id === 'server-clear') {
        target.menu = '';
        chooseServers([]);
      } else {
        target.menu = '';
        chooseLibraries([]);
      }
      return;
    }
    var option = el.closest('.select-option');
    if (option && dom.targetSelector.contains(option)) {
      ev.preventDefault();
      handleTargetOption(option);
      return;
    }
    if (el.closest('#server-control')) {
      ev.preventDefault();
      toggleTargetMenu('servers');
      return;
    }
    if (el.closest('#library-control')) {
      ev.preventDefault();
      if (!selectedServersOf().length) return;
      toggleTargetMenu('libraries');
    }
  }

  function onTargetKeydown(ev) {
    if (!ev.target || (ev.target !== dom.serverControl && ev.target !== dom.libraryControl)) return;
    if (ev.key === 'Enter' || ev.key === ' ' || ev.key === 'ArrowDown') {
      ev.preventDefault();
      if (ev.target === dom.serverControl) toggleTargetMenu('servers');
      else if (selectedServersOf().length) toggleTargetMenu('libraries');
    }
  }

  /* ============================ config load / save / generate ============================ */

  function resetTargetState() {
    target.menu = '';
    target.error = '';
    target.loading = false;
    target.servers = [];
    target.libraries = [];
    target.seq++;
  }

  async function loadConfig() {
    if (state.loadingConfig) return;
    var wasLoaded = state.loaded;
    state.loadingConfig = true;
    dom.configLoading.hidden = false;
    dom.configLoadError.hidden = true;
    setFormInert(true);
    updateActionButtons();
    scheduleHeight();
    try {
      var envelope = await requestEnvelope('/config', { timeoutMs: 30000 });
      if (state.disposed) return;
      var data = envelope ? envelope.data : null;
      if (!data || typeof data !== 'object' || Array.isArray(data)) throw new Error('配置数据格式异常');
      state.config = data;
      state.model = modelFromConfig(data);
      state.baseline = JSON.stringify(buildConfig());
      state.loaded = true;
      state.previewError = '';
      state.generated = null;
      releaseUnusedUrls();
      initRemembered(currentStyle());
      resetTargetState();
      closeTargetMenu();
      closeCardMenu();
      renderFormValues();
      refreshSampleUI();
      updateDirty();
      clearActionMessage();
      clearGenerateResult();
      hideGenerateProgress();
      dom.configLoading.hidden = true;
      dom.configLoadError.hidden = true;
      setFormInert(false);
      ensureAnimationSample(currentStyle());
      loadTargets(selectedServersOf(), true);
      updateActionButtons();
      scheduleHeight();
    } catch (err) {
      if (state.disposed) return;
      state.loaded = wasLoaded;
      dom.configLoading.hidden = true;
      dom.configLoadError.hidden = false;
      dom.configLoadErrorText.textContent = '配置读取失败：' + errorText(err, '请稍后重试');
      setFormInert(!wasLoaded);
      updateActionButtons();
      scheduleHeight();
    } finally {
      state.loadingConfig = false;
      if (!state.disposed) updateActionButtons();
    }
  }

  async function saveConfig() {
    if (!state.loaded || state.loadingConfig || state.saving || state.generating) return;
    state.saving = true;
    clearActionMessage();
    updateActionButtons();
    scheduleHeight();
    var payload = buildConfig();
    try {
      var envelope = await requestEnvelope('/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
        timeoutMs: 60000
      });
      if (state.disposed) return;
      state.config = mergeSavedConfig(payload, envelope ? envelope.data : null);
      state.baseline = JSON.stringify(buildConfig());
      updateDirty();
      var message = envelope && envelope.message ? String(envelope.message) : '配置已保存并生效';
      setActionMessage(message, 'success');
      notify({ tone: 'success', title: message });
    } catch (err) {
      if (state.disposed) return;
      var detail = errorText(err, '请稍后重试');
      setActionMessage('保存失败：' + detail, 'error');
      notify({ tone: 'error', title: '保存失败', detail: detail });
    } finally {
      state.saving = false;
      if (!state.disposed) {
        updateActionButtons();
        scheduleHeight();
      }
    }
  }

  function resetForm() {
    if (!state.loaded || state.loadingConfig || state.saving || state.generating) return;
    closeTargetMenu();
    closeCardMenu();
    state.model = modelFromConfig(state.config);
    state.baseline = JSON.stringify(buildConfig());
    state.previewError = '';
    state.generated = null;
    releaseUnusedUrls();
    initRemembered(currentStyle());
    resetTargetState();
    renderFormValues();
    refreshSampleUI();
    updateDirty();
    clearActionMessage();
    clearGenerateResult();
    hideGenerateProgress();
    updateActionButtons();
    loadTargets(selectedServersOf(), false);
    ensureAnimationSample(currentStyle());
    scheduleHeight();
    notify({ tone: 'info', title: '已重置为上次保存的配置' });
  }

  function updateGenerateProgress() {
    if (!state.generating || !dom.generateProgressText) return;
    var seconds = Math.max(0, Math.floor((Date.now() - state.generatingStartedAt) / 1000));
    dom.generateProgressText.textContent = '正在生成，已用时 ' + seconds + ' 秒…';
  }

  function hideGenerateProgress() {
    if (dom.generateProgress) dom.generateProgress.hidden = true;
    if (state.generatingTimer) {
      window.clearInterval(state.generatingTimer);
      state.generatingTimer = 0;
    }
  }

  function clearGenerateResult() {
    if (!dom.generateResult) return;
    dom.generateResult.hidden = true;
    dom.generateResult.className = 'generate-result';
    dom.generateResult.textContent = '';
  }

  function collectGenerationErrors(data) {
    var lines = [];
    if (data && Array.isArray(data.errors)) {
      data.errors.forEach(function (item) {
        if (typeof item === 'string') {
          if (item) lines.push(item);
          return;
        }
        if (!item || typeof item !== 'object') return;
        var label = item.name || item.library_name || item.library_id || '';
        var message = item.error || item.reason || item.message || '';
        if (label && message) lines.push(String(label) + '：' + String(message));
        else if (message) lines.push(String(message));
        else if (label) lines.push(String(label));
      });
    }
    if (!lines.length && data && Array.isArray(data.items)) {
      data.items.forEach(function (item) {
        if (!item || typeof item !== 'object') return;
        if (item.status === 'error' || item.error) {
          var label = item.name || item.library_id || '';
          var message = item.error || item.reason || '处理失败';
          lines.push(label ? String(label) + '：' + String(message) : String(message));
        }
      });
    }
    return lines;
  }

  function generationSummaryText(data) {
    data = data || {};
    var text = '处理 ' + toCount(data.library_count) + ' 个媒体库，生成 ' + toCount(data.generated_count)
      + ' 张，已上传 ' + toCount(data.updated_count) + ' 张，仅预览 ' + toCount(data.preview_count)
      + ' 张，未变化 ' + toCount(data.unchanged_count) + ' 张，跳过 ' + toCount(data.skipped_count)
      + ' 个（空库/无可用图片），失败 ' + toCount(data.error_count) + ' 张。';
    if (data.dry_run) text += '（预览模式，未上传）';
    return text;
  }

  function renderGenerateResult(title, summary, errors, tone) {
    dom.generateResult.textContent = '';
    dom.generateResult.className = 'generate-result is-' + (tone === 'error' ? 'error' : tone === 'warning' ? 'warning' : 'success');
    dom.generateResult.setAttribute('role', tone === 'error' || tone === 'warning' ? 'alert' : 'status');
    var heading = document.createElement('strong');
    heading.textContent = title;
    dom.generateResult.appendChild(heading);
    if (summary) {
      var p = document.createElement('p');
      p.textContent = summary;
      dom.generateResult.appendChild(p);
    }
    if (errors && errors.length) {
      var ul = document.createElement('ul');
      errors.slice(0, 30).forEach(function (line) {
        var li = document.createElement('li');
        li.textContent = line;
        ul.appendChild(li);
      });
      if (errors.length > 30) {
        var more = document.createElement('li');
        more.textContent = '另有 ' + (errors.length - 30) + ' 项失败，详见插件日志。';
        ul.appendChild(more);
      }
      dom.generateResult.appendChild(ul);
    }
    dom.generateResult.hidden = false;
  }

  function renderGenerateError(message) {
    renderGenerateResult('生成失败', message, [], 'error');
  }

  function refreshHistoryAfterGeneration() {
    history.stale = true;
    if (state.tab === 'data' || history.loaded) loadHistory();
  }

  async function runGenerate() {
    if (!state.loaded || state.loadingConfig || state.saving || state.generating) return;
    if (state.dirty) {
      clearGenerateResult();
      setActionMessage('请先保存配置后再生成', 'warning');
      notify({ tone: 'warning', title: '请先保存配置后再生成' });
      if (dom.saveBtn && typeof dom.saveBtn.focus === 'function') dom.saveBtn.focus();
      return;
    }
    state.generating = true;
    state.generatingStartedAt = Date.now();
    clearActionMessage();
    clearGenerateResult();
    dom.generateProgress.hidden = false;
    updateGenerateProgress();
    window.clearInterval(state.generatingTimer);
    state.generatingTimer = window.setInterval(updateGenerateProgress, 1000);
    updateActionButtons();
    scheduleHeight();
    try {
      var envelope = await requestEnvelope('/generate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
        timeoutMs: GENERATE_TIMEOUT_MS
      });
      if (state.disposed) return;
      var data = envelope && envelope.data && typeof envelope.data === 'object' ? envelope.data : {};
      var issues = collectGenerationErrors(data);
      var failed = toCount(data.error_count);
      var skipped = data.status === 'skipped';
      var skippedLibraries = toCount(data.skipped_count);
      var message = envelope && envelope.message ? String(envelope.message) : '';
      var summary = skipped ? (message || '已跳过生成') : generationSummaryText(data);
      var title = skipped ? '生成已跳过' : (issues.length || failed > 0 ? '生成完成，存在失败项'
        : (skippedLibraries > 0 && !toCount(data.generated_count) ? '生成完成（空媒体库已跳过）' : '生成完成'));
      var tone = skipped || issues.length || failed > 0 ? 'warning' : 'success';
      renderGenerateResult(title, summary, issues, tone);
      notify({ tone: tone, title: title, detail: summary });
    } catch (err) {
      if (state.disposed) return;
      var detail = errorText(err, '生成失败，请重试');
      renderGenerateError(detail);
      notify({ tone: 'error', title: '生成失败', detail: detail });
    } finally {
      hideGenerateProgress();
      state.generating = false;
      if (!state.disposed) {
        updateActionButtons();
        refreshHistoryAfterGeneration();
        scheduleHeight();
      }
    }
  }

  function updateActionButtons() {
    if (!dom.saveBtn) return;
    var busy = !state.loaded || state.loadingConfig || state.saving || state.generating;
    dom.saveBtn.disabled = busy;
    dom.resetBtn.disabled = busy;
    dom.generateBtn.disabled = busy;
    dom.saveBtn.textContent = state.saving ? '保存中…' : '保存';
    dom.generateBtn.textContent = state.generating ? '正在生成…' : '立即生成';
    dom.saveBtn.setAttribute('aria-busy', state.saving ? 'true' : 'false');
    dom.generateBtn.setAttribute('aria-busy', state.generating ? 'true' : 'false');
    updatePreviewButton();
  }

  /* ============================ history view ============================ */

  function isAnimatedRow(row) {
    if (!row) return false;
    return row.animated === true || row.animated === 'true' || row.animated === 1 || row.animated === '1';
  }

  function historyServerOptions() {
    var list = [{ value: '', title: '全部' }];
    var seen = Object.create(null);
    history.rows.forEach(function (row) {
      var id = isNil(row.server_id) ? '' : String(row.server_id);
      if (id === '' || seen[id]) return;
      seen[id] = true;
      var title = isNil(row.server_name) || row.server_name === '' ? id : String(row.server_name);
      list.push({ value: id, title: title });
    });
    return list;
  }

  function historyLibraryOptions() {
    var list = [{ value: '', title: '全部' }];
    var seen = Object.create(null);
    history.rows.forEach(function (row) {
      var serverId = isNil(row.server_id) ? '' : String(row.server_id);
      var libraryId = isNil(row.library_id) ? '' : String(row.library_id);
      if (serverId === '') return;
      if (history.server && serverId !== history.server) return;
      var value = serverId + '|' + libraryId;
      if (seen[value]) return;
      seen[value] = true;
      var serverName = isNil(row.server_name) || row.server_name === '' ? serverId : String(row.server_name);
      var libraryName = isNil(row.name) || row.name === '' ? libraryId : String(row.name);
      list.push({ value: value, title: serverName + '：' + libraryName });
    });
    return list;
  }

  function historyFiltered() {
    return history.rows.filter(function (row) {
      if (history.server && String(row.server_id) !== history.server) return false;
      if (history.library && (String(row.server_id) + '|' + String(row.library_id)) !== history.library) return false;
      if (history.kind && (isAnimatedRow(row) ? 'dynamic' : 'static') !== history.kind) return false;
      if (history.status && String(row.status || '') !== history.status) return false;
      return true;
    });
  }

  function historyVisible() {
    return historyFiltered().slice(0, history.shown);
  }

  function normalizeHistoryFilters() {
    var servers = historyServerOptions().map(function (item) { return item.value; });
    if (history.server && servers.indexOf(history.server) < 0) {
      history.server = '';
      history.library = '';
    }
    var libraries = historyLibraryOptions().map(function (item) { return item.value; });
    if (history.library && libraries.indexOf(history.library) < 0) history.library = '';
  }

  function fillSelectOptions(select, options, value) {
    select.textContent = '';
    options.forEach(function (item) {
      var option = document.createElement('option');
      option.value = item.value;
      option.textContent = item.title;
      select.appendChild(option);
    });
    var valid = options.some(function (item) { return item.value === value; });
    select.value = valid ? value : '';
  }

  function renderHistoryFilterSelects() {
    if (!dom.filterServer) return;
    normalizeHistoryFilters();
    fillSelectOptions(dom.filterServer, historyServerOptions(), history.server);
    fillSelectOptions(dom.filterLibrary, historyLibraryOptions(), history.library);
    dom.filterKind.value = history.kind;
    if (dom.filterKind.value !== history.kind) {
      history.kind = '';
      dom.filterKind.value = '';
    }
    dom.filterStatus.value = history.status;
    if (dom.filterStatus.value !== history.status) {
      history.status = '';
      dom.filterStatus.value = '';
    }
  }

  function historyCardDetails(row) {
    var style = HISTORY_STYLE_LABELS[row.style] || String(row.style || '');
    var resolution = String(row.resolution || '');
    var format = String(row.format || '').toUpperCase();
    var bytes = Number(row.bytes || 0);
    if (!isFinite(bytes) || bytes < 0) bytes = 0;
    return style + ' · ' + resolution + ' · ' + format + ' · ' + (bytes / 1048576).toFixed(2) + ' MB';
  }

  function formatHistoryDate(value) {
    if (!value) return '';
    var date = new Date(value);
    if (isNaN(date.getTime())) return String(value);
    try {
      return date.toLocaleString('zh-CN', { hour12: false });
    } catch (err) {
      return date.toLocaleString();
    }
  }

  function historyCardHtml(row) {
    var id = String(isNil(row.id) ? '' : row.id);
    var name = String(isNil(row.name) ? '' : row.name);
    var serverName = isNil(row.server_name) || row.server_name === ''
      ? String(isNil(row.server_id) ? '' : row.server_id)
      : String(row.server_name);
    var animated = isAnimatedRow(row);
    var statusLabel = row.status === 'updated' ? '已上传' : '仅预览';
    var details = historyCardDetails(row);
    var created = String(isNil(row.created_at) ? '' : row.created_at);
    var url = history.urls[id] || '';
    var selected = history.selected.indexOf(id) >= 0;
    var batchHidden = history.batch ? '' : ' hidden';
    var image = url
      ? '<img data-thumb-id="' + escapeHtml(id) + '" src="' + escapeHtml(url) + '" alt="' + escapeHtml(name) + '" loading="lazy">'
      : '<img data-thumb-id="' + escapeHtml(id) + '" alt="' + escapeHtml(name) + '" loading="lazy" hidden>';
    return '<article class="history-card' + (selected ? ' selected' : '') + '" data-row-id="' + escapeHtml(id) + '">'
      + '<button type="button" class="thumbnail" data-action="thumb" data-id="' + escapeHtml(id) + '" aria-label="查看 ' + escapeHtml(name) + '">'
      + '<span class="thumb-placeholder" data-placeholder-for="' + escapeHtml(id) + '"' + (url ? ' hidden' : '') + '>正在加载封面…</span>'
      + image
      + (animated ? '<span class="dynamic">动态 · 点击播放</span>' : '')
      + '</button>'
      + '<button type="button" class="check-btn" data-action="select" data-id="' + escapeHtml(id) + '" role="checkbox" aria-checked="' + (selected ? 'true' : 'false') + '" aria-label="选择 ' + escapeHtml(name) + '"' + batchHidden + '>'
      + '<span class="check-box" aria-hidden="true">' + iconHtml('check') + '</span>'
      + '</button>'
      + '<div class="details">'
      + '<div class="title"><strong>' + escapeHtml(name) + '</strong><span>' + escapeHtml(serverName) + '</span><small>' + statusLabel + '</small></div>'
      + '<time datetime="' + escapeHtml(created) + '">' + escapeHtml(formatHistoryDate(created)) + '</time>'
      + '<p class="cover-details" title="' + escapeHtml(details) + '">' + escapeHtml(details) + '</p>'
      + '</div>'
      + '<div class="actions">'
      + '<button type="button" class="btn text small" data-action="view" data-id="' + escapeHtml(id) + '">查看大图</button>'
      + '<button type="button" class="btn text small" data-action="download" data-id="' + escapeHtml(id) + '">下载</button>'
      + '<button type="button" class="icon-btn" data-action="menu" data-id="' + escapeHtml(id) + '" aria-label="更多操作" aria-haspopup="menu" aria-expanded="false">' + iconHtml('dots') + '</button>'
      + '</div>'
      + '</article>';
  }

  function updateHistorySelectionInDom() {
    if (!dom.historyGallery) return;
    var cards = dom.historyGallery.querySelectorAll('.history-card');
    for (var i = 0; i < cards.length; i++) {
      var card = cards[i];
      var id = card.getAttribute('data-row-id');
      var selected = history.selected.indexOf(id) >= 0;
      card.classList.toggle('selected', selected);
      var check = card.querySelector('.check-btn');
      if (check) {
        check.hidden = !history.batch;
        check.setAttribute('aria-checked', selected ? 'true' : 'false');
      }
      var menuBtn = card.querySelector('[data-action="menu"]');
      if (menuBtn) {
        var expanded = !dom.cardMenu.hidden && history.menuRowId === id;
        menuBtn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
      }
    }
  }

  function renderHistoryState() {
    if (!dom.coverHistory) return;
    var filtered = historyFiltered();
    var visible = filtered.slice(0, history.shown);
    dom.metricGenerated.textContent = isNil(history.counts.generated) ? '0' : String(history.counts.generated);
    dom.metricUploaded.textContent = isNil(history.counts.uploaded) ? '0' : String(history.counts.uploaded);
    dom.metricPreview.textContent = isNil(history.counts.preview) ? '0' : String(history.counts.preview);
    dom.metricFailed.textContent = isNil(history.counts.failed) ? '0' : String(history.counts.failed);
    dom.historyLimitText.textContent = '最近 ' + history.limit + ' 张';
    dom.historyError.hidden = !history.error;
    dom.historyErrorText.textContent = history.error || '';
    dom.historyRetry.disabled = history.busy;
    dom.historyLoading.hidden = !history.busy;
    dom.historyEmpty.hidden = !(!history.busy && filtered.length === 0);
    dom.historyBatch.hidden = !history.batch;
    dom.batchCount.textContent = '已选 ' + history.selected.length + ' 张';
    dom.batchDelete.disabled = !history.selected.length || history.busy || state.acting;
    dom.batchToggle.textContent = history.batch ? '退出多选' : '批量清理';
    dom.historySentinel.textContent = (visible.length >= filtered.length ? '已全部加载' : '下滑加载更多')
      + ' · ' + visible.length + ' / ' + filtered.length + ' 张';
    dom.historyRefresh.disabled = history.busy;
    dom.historyRefresh.setAttribute('aria-busy', history.busy ? 'true' : 'false');
    dom.historyRefreshTop.disabled = history.busy;
    dom.historyRefreshTop.setAttribute('aria-busy', history.busy ? 'true' : 'false');
    updateHistorySelectionInDom();
  }

  function renderHistoryGallery() {
    if (!dom.historyGallery) return;
    closeCardMenu();
    var visible = historyVisible();
    var html = '';
    visible.forEach(function (row) { html += historyCardHtml(row); });
    dom.historyGallery.innerHTML = html;
    updateHistorySelectionInDom();
  }

  function releaseHistoryThumbs() {
    Object.keys(history.urls).forEach(function (id) {
      var url = history.urls[id];
      if (url) {
        try { URL.revokeObjectURL(url); } catch (err) { /* ignore */ }
      }
    });
    history.urls = Object.create(null);
    history.fetching = Object.create(null);
    history.thumbVersion++;
  }

  function applyThumbToDom(rowId, url) {
    if (!dom.historyGallery) return;
    var images = dom.historyGallery.querySelectorAll('img[data-thumb-id]');
    for (var i = 0; i < images.length; i++) {
      if (images[i].getAttribute('data-thumb-id') === rowId) {
        images[i].src = url;
        images[i].hidden = false;
        break;
      }
    }
    var placeholders = dom.historyGallery.querySelectorAll('[data-placeholder-for]');
    for (var j = 0; j < placeholders.length; j++) {
      if (placeholders[j].getAttribute('data-placeholder-for') === rowId) {
        placeholders[j].hidden = true;
        break;
      }
    }
  }

  function loadHistoryThumbs() {
    var ticket = history.thumbVersion;
    (async function () {
      var rows = historyVisible();
      for (var i = 0; i < rows.length; i++) {
        if (state.disposed || ticket !== history.thumbVersion) return;
        var row = rows[i];
        var id = String(isNil(row.id) ? '' : row.id);
        if (id === '' || history.urls[id]) continue;
        var key = ticket + ':' + id;
        if (history.fetching[key]) continue;
        history.fetching[key] = true;
        try {
          var blob = await fetchImageBlob('/history_image?id=' + encodeURIComponent(id) + '&thumbnail=1', { timeoutMs: 60000 });
          if (state.disposed || ticket !== history.thumbVersion) return;
          var url = URL.createObjectURL(blob);
          history.urls[id] = url;
          applyThumbToDom(id, url);
        } catch (err) {
          if (state.disposed || ticket !== history.thumbVersion) return;
          history.error = errorText(err, '历史封面加载失败');
          renderHistoryState();
        } finally {
          delete history.fetching[key];
        }
      }
    })();
  }

  async function loadHistory() {
    if (history.busy) return;
    history.busy = true;
    history.error = '';
    history.stale = true;
    renderHistoryState();
    scheduleHeight();
    var seq = ++history.loadSeq;
    var succeeded = false;
    try {
      var data = await requestJSON('/history', { timeoutMs: 30000 });
      if (seq !== history.loadSeq || state.disposed) return;
      data = data && typeof data === 'object' ? data : {};
      history.rows = Array.isArray(data.items) ? data.items : [];
      history.limit = toPositiveInt(data.limit) || 50;
      history.counts = data.counts && typeof data.counts === 'object' ? data.counts : {};
      history.loaded = true;
      history.stale = false;
      history.shown = HISTORY_PAGE_SIZE;
      history.selected = [];
      closeCardMenu();
      releaseHistoryThumbs();
      normalizeHistoryFilters();
      renderHistoryFilterSelects();
      renderHistoryState();
      renderHistoryGallery();
      succeeded = true;
    } catch (err) {
      if (seq !== history.loadSeq || state.disposed) return;
      history.error = errorText(err, '历史封面加载失败');
    } finally {
      if (seq === history.loadSeq) {
        history.busy = false;
        if (!state.disposed) {
          renderHistoryState();
          scheduleHeight();
          if (succeeded) loadHistoryThumbs();
        }
      }
    }
  }

  function moreHistory() {
    if (history.busy) return;
    var filtered = historyFiltered();
    if (history.shown >= filtered.length) return;
    history.shown += HISTORY_PAGE_SIZE;
    renderHistoryState();
    renderHistoryGallery();
    loadHistoryThumbs();
  }

  function setupHistoryObserver() {
    if (history.observer) {
      history.observer.disconnect();
      history.observer = null;
    }
    if (typeof IntersectionObserver !== 'function' || state.tab !== 'data') return;
    history.observer = new IntersectionObserver(function (entries) {
      if (entries && entries.length && entries[0].isIntersecting) moreHistory();
    }, { rootMargin: '100px' });
    history.observer.observe(dom.historySentinel);
  }

  function onHistoryFilterChange(key) {
    if (key === 'server') {
      history.server = dom.filterServer.value;
      history.library = '';
    } else if (key === 'library') {
      history.library = dom.filterLibrary.value;
    } else if (key === 'kind') {
      history.kind = dom.filterKind.value;
    } else if (key === 'status') {
      history.status = dom.filterStatus.value;
    }
    closeCardMenu();
    renderHistoryFilterSelects();
    releaseHistoryThumbs();
    history.shown = HISTORY_PAGE_SIZE;
    history.selected = [];
    renderHistoryState();
    renderHistoryGallery();
    loadHistoryThumbs();
  }

  function toggleHistoryBatch() {
    history.batch = !history.batch;
    history.selected = [];
    closeCardMenu();
    renderHistoryState();
    scheduleHeight();
  }

  function toggleHistorySelect(id) {
    id = String(id);
    var index = history.selected.indexOf(id);
    if (index >= 0) history.selected.splice(index, 1);
    else history.selected.push(id);
    renderHistoryState();
  }

  function selectAllLoadedHistory() {
    history.selected = historyVisible().map(function (row) { return String(isNil(row.id) ? '' : row.id); }).filter(function (id) { return id !== ''; });
    renderHistoryState();
  }

  function clearHistorySelection() {
    history.selected = [];
    renderHistoryState();
  }

  function findHistoryRow(id) {
    id = String(id);
    for (var i = 0; i < history.rows.length; i++) {
      if (String(isNil(history.rows[i].id) ? '' : history.rows[i].id) === id) return history.rows[i];
    }
    return null;
  }

  function historyDownloadSuffix(row) {
    var suffix = String(row && row.suffix ? row.suffix : '').trim().replace(/^\./, '');
    if (suffix) return suffix;
    var format = String(row && row.format ? row.format : '').toLowerCase();
    if (format === 'jpeg') return 'jpg';
    if (format === 'apng') return 'png';
    return format || 'jpg';
  }

  function triggerDownload(blob, filename) {
    var url = URL.createObjectURL(blob);
    var anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = filename;
    anchor.rel = 'noopener';
    anchor.style.display = 'none';
    document.body.appendChild(anchor);
    try {
      anchor.click();
    } catch (err) { /* ignore */ }
    window.setTimeout(function () {
      if (anchor.parentNode) anchor.parentNode.removeChild(anchor);
      try { URL.revokeObjectURL(url); } catch (err) { /* ignore */ }
    }, 1000);
  }

  function openHistoryImage(row, download) {
    if (!row) return;
    closeCardMenu();
    history.error = '';
    renderHistoryState();
    var seq = ++history.previewSeq;
    var id = String(isNil(row.id) ? '' : row.id);
    var name = String(isNil(row.name) ? '' : row.name);
    fetchImageBlob('/history_image?id=' + encodeURIComponent(id), { timeoutMs: 60000 }).then(function (blob) {
      if (state.disposed || seq !== history.previewSeq) return;
      if (download) {
        triggerDownload(blob, name + '-' + id + '.' + historyDownloadSuffix(row));
        return;
      }
      if (history.previewUrl) {
        try { URL.revokeObjectURL(history.previewUrl); } catch (err) { /* ignore */ }
        history.previewUrl = '';
      }
      var url = URL.createObjectURL(blob);
      history.previewUrl = url;
      dom.historyPreviewTitle.textContent = name + ' · 历史封面';
      dom.historyPreviewImage.src = url;
      dom.historyPreviewImage.alt = name;
      if (!dom.historyPreviewDialog.open) dom.historyPreviewDialog.showModal();
    }).catch(function (err) {
      if (state.disposed || seq !== history.previewSeq) return;
      var message = errorText(err, '历史封面加载失败');
      history.error = message;
      renderHistoryState();
      notify({ tone: 'error', title: '历史封面加载失败', detail: message });
    });
  }

  function closeHistoryPreview() {
    /* Revoke on the explicit close path too, so cleanup does not depend on the
       asynchronous native `close` event firing order. */
    if (history.previewUrl) {
      try { URL.revokeObjectURL(history.previewUrl); } catch (err) { /* ignore */ }
      history.previewUrl = '';
    }
    if (dom.historyPreviewDialog && dom.historyPreviewDialog.open) dom.historyPreviewDialog.close();
  }

  function openConfirm(kind, ids) {
    ids = (ids || []).map(String).filter(function (value) { return value !== ''; });
    if (!ids.length) return;
    closeCardMenu();
    closeTargetMenu();
    state.confirmState = { kind: kind, ids: ids.slice() };
    if (kind === 'delete') {
      dom.confirmTitle.textContent = '清理 ' + ids.length + ' 张历史封面？';
      dom.confirmBody.textContent = HISTORY_DELETE_CONFIRM;
      dom.confirmOk.textContent = '清理';
      dom.confirmOk.className = 'btn danger';
      dom.confirmIcon.className = 'confirm-icon danger';
      dom.confirmIcon.innerHTML = iconHtml('trash');
    } else {
      dom.confirmTitle.textContent = '重新应用这张封面？';
      dom.confirmBody.textContent = HISTORY_APPLY_CONFIRM;
      dom.confirmOk.textContent = '应用封面';
      dom.confirmOk.className = 'btn primary';
      dom.confirmIcon.className = 'confirm-icon primary';
      dom.confirmIcon.innerHTML = iconHtml('refresh');
    }
    state.acting = false;
    updateConfirmBusy();
    if (!dom.confirmDialog.open) dom.confirmDialog.showModal();
  }

  function closeConfirmDialog() {
    if (dom.confirmDialog && dom.confirmDialog.open) dom.confirmDialog.close();
  }

  function updateConfirmBusy() {
    var busy = state.acting || history.busy;
    dom.confirmOk.disabled = busy;
    dom.confirmCancel.disabled = busy;
    dom.confirmOk.setAttribute('aria-busy', state.acting ? 'true' : 'false');
  }

  function askDelete(ids) {
    if (state.acting || history.busy) return;
    ids = (Array.isArray(ids) ? ids : []).map(String).filter(function (value) { return value !== ''; });
    if (!ids.length) return;
    openConfirm('delete', ids);
  }

  function askApply(id) {
    if (state.acting || history.busy) return;
    id = String(isNil(id) ? '' : id);
    if (!id) return;
    openConfirm('apply', [id]);
  }

  async function executeConfirm() {
    if (state.acting || history.busy || !state.confirmState) return;
    var confirmState = { kind: state.confirmState.kind, ids: state.confirmState.ids.slice() };
    var ids = confirmState.ids;
    state.acting = true;
    updateConfirmBusy();
    try {
      if (confirmState.kind === 'delete') {
        await requestJSON('/history_delete', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ids: ids }),
          timeoutMs: 60000
        });
      } else {
        await requestJSON('/history_apply', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id: ids[0] }),
          timeoutMs: 120000
        });
      }
    } catch (err) {
      state.acting = false;
      if (!state.disposed) {
        updateConfirmBusy();
        renderHistoryState();
        var detail = errorText(err, '封面操作失败，请重试');
        notify({ tone: 'error', title: '封面操作失败', detail: detail });
      }
      return;
    }
    state.acting = false;
    if (state.disposed) return;
    updateConfirmBusy();
    closeConfirmDialog();
    notify({
      tone: 'success',
      title: confirmState.kind === 'delete' ? '历史封面已清理' : '封面已重新应用'
    });
    history.stale = true;
    loadHistory();
  }

  function openCardMenu(rowId, anchor) {
    if (!anchor || history.busy || state.acting) return;
    rowId = String(rowId);
    var row = findHistoryRow(rowId);
    if (!row) return;
    closeTargetMenu();
    history.menuRowId = rowId;
    dom.cardMenu.hidden = false;
    var menuButtons = dom.historyGallery.querySelectorAll('[data-action="menu"]');
    for (var i = 0; i < menuButtons.length; i++) menuButtons[i].setAttribute('aria-expanded', 'false');
    anchor.setAttribute('aria-expanded', 'true');
    var rect = anchor.getBoundingClientRect();
    var menuWidth = dom.cardMenu.offsetWidth || 180;
    var menuHeight = dom.cardMenu.offsetHeight || 96;
    var left = rect.right - menuWidth;
    if (left < 8) left = 8;
    if (left + menuWidth > window.innerWidth - 8) left = Math.max(8, window.innerWidth - menuWidth - 8);
    var top = rect.bottom + 4;
    if (top + menuHeight > window.innerHeight - 8 && rect.top - menuHeight - 4 >= 8) {
      top = rect.top - menuHeight - 4;
    }
    if (top < 8) top = 8;
    dom.cardMenu.style.left = Math.round(left) + 'px';
    dom.cardMenu.style.top = Math.round(top) + 'px';
  }

  function closeCardMenu() {
    if (!dom.cardMenu || dom.cardMenu.hidden) {
      history.menuRowId = '';
      return;
    }
    dom.cardMenu.hidden = true;
    history.menuRowId = '';
    if (dom.historyGallery) {
      var menuButtons = dom.historyGallery.querySelectorAll('[data-action="menu"]');
      for (var i = 0; i < menuButtons.length; i++) menuButtons[i].setAttribute('aria-expanded', 'false');
    }
  }

  function onGalleryClick(ev) {
    var targetEl = ev.target && ev.target.closest ? ev.target.closest('[data-action]') : null;
    if (!targetEl || !dom.historyGallery.contains(targetEl)) return;
    var action = targetEl.getAttribute('data-action');
    var id = targetEl.getAttribute('data-id');
    if (action === 'thumb') {
      if (history.batch) toggleHistorySelect(id);
      else openHistoryImage(findHistoryRow(id), false);
    } else if (action === 'view') {
      openHistoryImage(findHistoryRow(id), false);
    } else if (action === 'select') {
      toggleHistorySelect(id);
    } else if (action === 'download') {
      openHistoryImage(findHistoryRow(id), true);
    } else if (action === 'menu') {
      if (!dom.cardMenu.hidden && history.menuRowId === String(id)) closeCardMenu();
      else openCardMenu(id, targetEl);
    }
  }

  function onHistoryScroll() {
    closeCardMenu();
    var el = dom.historyMain;
    if (!el) return;
    if (el.scrollHeight - el.scrollTop - el.clientHeight < HISTORY_SCROLL_THRESHOLD) moreHistory();
  }

  var SUB_TABS = ['run', 'style', 'animation', 'storage'];

  function showSubTab(sub, silent) {
    var next = SUB_TABS.indexOf(sub) >= 0 ? sub : 'run';
    state.subTab = next;
    dom.subTabs.forEach(function (tab) {
      var active = tab.getAttribute('data-subtab') === next;
      tab.classList.toggle('is-active', active);
      tab.setAttribute('aria-selected', active ? 'true' : 'false');
      tab.tabIndex = active ? 0 : -1;
    });
    dom.subPanels.forEach(function (panel) {
      panel.hidden = panel.getAttribute('data-subpanel') !== next;
    });
    if (dom.configForm) dom.configForm.scrollTop = 0;
    closeTargetMenu();
    if (!silent) scheduleHeight();
  }

  function showTab(tab, silent) {
    var next = tab === 'config' ? 'config' : 'data';
    state.tab = next;
    dom.app.classList.toggle('is-data', next === 'data');
    dom.app.classList.toggle('is-config', next === 'config');
    syncPanelLockClass();
    if (dom.pageTabs) {
      dom.pageTabs.forEach(function (btn) {
        var on = btn.getAttribute('data-page-tab') === next;
        btn.classList.toggle('is-active', on);
        btn.setAttribute('aria-selected', on ? 'true' : 'false');
        btn.tabIndex = on ? 0 : -1;
      });
    }
    dom.panelConfig.hidden = next !== 'config';
    dom.panelData.hidden = next !== 'data';
    closeTargetMenu();
    closeCardMenu();
    if (next === 'data') {
      if (dom.historyMain && !silent) dom.historyMain.scrollTop = 0;
      if (!history.loaded || history.stale) loadHistory();
      else renderHistoryState();
      setupHistoryObserver();
      scheduleHeight();
    } else {
      if (history.observer) {
        history.observer.disconnect();
        history.observer = null;
      }
      showSubTab(state.subTab, true);
      scheduleHeight();
    }
  }

  /* ============================ event wiring ============================ */

  function onDocumentClick(ev) {
    var el = ev.target && ev.target.closest ? ev.target : null;
    if (target.menu && el && !el.closest('#target-selector')) closeTargetMenu();
    if (dom.cardMenu && !dom.cardMenu.hidden && el) {
      if (!el.closest('#card-menu') && !el.closest('[data-action="menu"]')) closeCardMenu();
    }
  }

  function onDocumentKeydown(ev) {
    if (ev.key !== 'Escape') return;
    if (target.menu) {
      closeTargetMenu();
      return;
    }
    if (dom.cardMenu && !dom.cardMenu.hidden) closeCardMenu();
  }

  function onWindowResize() {
    syncPanelLockClass();
    closeCardMenu();
    if (target.menu) adjustTargetMenuSpacerSoon();
    scheduleHeight();
  }

  function onPageHide() {
    state.disposed = true;
    window.clearTimeout(state.heightSettleTimer);
    state.previewRequestSeq++;
    window.clearTimeout(state.toastTimer);
    window.clearTimeout(state.toastHideTimer);
    hideGenerateProgress();
    if (history.observer) {
      history.observer.disconnect();
      history.observer = null;
    }
    releaseHistoryThumbs();
    if (history.previewUrl) {
      try { URL.revokeObjectURL(history.previewUrl); } catch (err) { /* ignore */ }
      history.previewUrl = '';
    }
    releaseAllOwnedUrls();
  }

  function bindEvents() {
    dom.configForm.addEventListener('submit', function (ev) { ev.preventDefault(); });

    dom.controls.forEach(function (control) {
      var key = control.getAttribute('data-model');
      var type = control.getAttribute('data-type');
      if (type === 'boolean') {
        control.addEventListener('change', function () {
          state.model[key] = Boolean(control.checked);
          afterModelChange(key);
        });
      } else if (type === 'select') {
        control.addEventListener('change', function () {
          state.model[key] = control.value;
          syncFieldState(control);
          afterModelChange(key);
        });
      } else if (type === 'number') {
        control.addEventListener('input', function () {
          var raw = control.value;
          var value = raw === '' ? 0 : Number(raw);
          if (!isFinite(value)) value = 0;
          state.model[key] = value;
          syncFieldState(control);
          afterModelChange(key);
        });
        control.addEventListener('blur', function () {
          if (control.value === '') {
            control.value = '0';
            syncFieldState(control);
          }
        });
      } else {
        control.addEventListener('input', function () {
          state.model[key] = control.value;
          syncFieldState(control);
          afterModelChange(key);
        });
      }
    });

    dom.modeSelect.addEventListener('change', function () { onModeChange(dom.modeSelect.value); });

    dom.triggerClear.addEventListener('click', function () {
      state.model.trigger_event = '';
      dom.triggerEvent.value = '';
      syncFieldState(dom.triggerEvent);
      afterModelChange('trigger_event');
    });

    var backgroundInput = document.getElementById('f-background_color');
    backgroundInput.addEventListener('focus', function () {
      backgroundInput.setAttribute('placeholder', '留空自动取色，如 #101828');
    });
    backgroundInput.addEventListener('blur', function () {
      backgroundInput.removeAttribute('placeholder');
    });
    var titleInput = document.getElementById('f-title_config');
    titleInput.addEventListener('focus', function () {
      titleInput.setAttribute('placeholder', '电影=电影|MOVIES\n剧集=剧集|TV SERIES');
    });
    titleInput.addEventListener('blur', function () {
      titleInput.removeAttribute('placeholder');
    });

    dom.sampleButton.addEventListener('click', function () { openSamplePreview(); });
    dom.previewBtn.addEventListener('click', function () { renderCurrentPreview(); });
    dom.previewScale.addEventListener('click', function () {
      if (!state.bigPreview) return;
      state.bigPreview.actualSize = !state.bigPreview.actualSize;
      syncBigPreviewUI();
    });
    dom.previewClose.addEventListener('click', function () { closeBigPreview(); });
    dom.stylePreviewDialog.addEventListener('click', function (ev) {
      if (ev.target === dom.stylePreviewDialog) closeBigPreview();
    });
    dom.stylePreviewDialog.addEventListener('close', function () {
      if (dom.stylePreviewDialog.open) return;
      state.previewRequestSeq++;
      state.bigPreview = null;
      dom.previewDialogImage.removeAttribute('src');
      releaseUnusedUrls();
    });

    dom.saveBtn.addEventListener('click', function () { saveConfig(); });
    dom.resetBtn.addEventListener('click', function () { resetForm(); });
    dom.generateBtn.addEventListener('click', function () { runGenerate(); });
    dom.configRetry.addEventListener('click', function () { loadConfig(); });

    dom.subTabs.forEach(function (tab) {
      tab.addEventListener('click', function () {
        var sub = tab.getAttribute('data-subtab');
        if (sub !== state.subTab) showSubTab(sub);
      });
    });
    dom.configTabs.addEventListener('keydown', function (ev) {
      if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight' && ev.key !== 'Home' && ev.key !== 'End') return;
      ev.preventDefault();
      var idx = SUB_TABS.indexOf(state.subTab);
      var nextIdx = idx;
      if (ev.key === 'ArrowRight') nextIdx = (idx + 1) % SUB_TABS.length;
      else if (ev.key === 'ArrowLeft') nextIdx = (idx - 1 + SUB_TABS.length) % SUB_TABS.length;
      else if (ev.key === 'Home') nextIdx = 0;
      else if (ev.key === 'End') nextIdx = SUB_TABS.length - 1;
      if (nextIdx !== idx) showSubTab(SUB_TABS[nextIdx]);
      var activeTab = dom.subTabs.filter(function (tab) { return tab.getAttribute('data-subtab') === SUB_TABS[nextIdx]; })[0];
      if (activeTab) activeTab.focus();
    });

    dom.targetSelector.addEventListener('click', onTargetClick);
    dom.targetSelector.addEventListener('keydown', onTargetKeydown);
    dom.targetRetry.addEventListener('click', function () {
      loadTargets(selectedServersOf(), false);
    });

    dom.historyRefreshTop.addEventListener('click', function () { loadHistory(); });
    dom.pageTabs.forEach(function (btn) {
      btn.addEventListener('click', function () {
        var target = btn.getAttribute('data-page-tab');
        if (target !== state.tab) showTab(target);
      });
    });
    dom.pageNav.addEventListener('keydown', function (ev) {
      if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight' && ev.key !== 'Home' && ev.key !== 'End') return;
      ev.preventDefault();
      var next = (ev.key === 'ArrowLeft' || ev.key === 'Home') ? 'data' : 'config';
      if (ev.key === 'ArrowRight' && next === 'config' && state.tab === 'config') next = 'data';
      else if (ev.key === 'ArrowLeft' && next === 'data' && state.tab === 'data') next = 'config';
      showTab(next);
      dom.pageTabs.forEach(function (b) {
        if (b.getAttribute('data-page-tab') === next) b.focus();
      });
    });
    dom.historyRefresh.addEventListener('click', function () { loadHistory(); });
    dom.historyRetry.addEventListener('click', function () { loadHistory(); });
    dom.batchToggle.addEventListener('click', toggleHistoryBatch);
    dom.batchSelectAll.addEventListener('click', selectAllLoadedHistory);
    dom.batchClear.addEventListener('click', clearHistorySelection);
    dom.batchDelete.addEventListener('click', function () { askDelete(history.selected); });
    dom.filterServer.addEventListener('change', function () { onHistoryFilterChange('server'); });
    dom.filterLibrary.addEventListener('change', function () { onHistoryFilterChange('library'); });
    dom.filterKind.addEventListener('change', function () { onHistoryFilterChange('kind'); });
    dom.filterStatus.addEventListener('change', function () { onHistoryFilterChange('status'); });
    dom.historyMain.addEventListener('scroll', onHistoryScroll, { passive: true });
    dom.historyGallery.addEventListener('click', onGalleryClick);

    dom.historyPreviewClose.addEventListener('click', closeHistoryPreview);
    dom.historyPreviewDialog.addEventListener('click', function (ev) {
      if (ev.target === dom.historyPreviewDialog) closeHistoryPreview();
    });
    dom.historyPreviewDialog.addEventListener('close', function () {
      if (dom.historyPreviewDialog.open) return;
      history.previewSeq++;
      if (history.previewUrl) {
        try { URL.revokeObjectURL(history.previewUrl); } catch (err) { /* ignore */ }
        history.previewUrl = '';
      }
      dom.historyPreviewImage.removeAttribute('src');
      dom.historyPreviewImage.alt = '';
    });

    dom.cardMenu.addEventListener('click', function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-menu-action]') : null;
      if (!btn) return;
      var action = btn.getAttribute('data-menu-action');
      var rowId = history.menuRowId;
      closeCardMenu();
      if (!rowId) return;
      if (action === 'apply') askApply(rowId);
      else if (action === 'delete') askDelete([rowId]);
    });

    dom.confirmCancel.addEventListener('click', function () {
      if (state.acting) return;
      closeConfirmDialog();
    });
    dom.confirmOk.addEventListener('click', function () { executeConfirm(); });
    dom.confirmDialog.addEventListener('cancel', function (ev) {
      if (state.acting) {
        ev.preventDefault();
        return;
      }
      state.confirmState = null;
    });
    dom.confirmDialog.addEventListener('click', function (ev) {
      if (ev.target === dom.confirmDialog && !state.acting) closeConfirmDialog();
    });
    dom.confirmDialog.addEventListener('close', function () {
      if (dom.confirmDialog.open) return;
      state.confirmState = null;
      renderHistoryState();
    });

    document.addEventListener('click', onDocumentClick);
    document.addEventListener('keydown', onDocumentKeydown);
    window.addEventListener('resize', onWindowResize);
    window.addEventListener('pagehide', onPageHide);
  }

  function bindBridgeHooks() {
    if (!bridge) return;
    if (typeof bridge.getTheme === 'function') {
      try {
        var themeRequest = bridge.getTheme();
        if (themeRequest && typeof themeRequest.catch === 'function') themeRequest.catch(function () { });
      } catch (err) { /* ignore */ }
    }
    if (typeof bridge.onRefresh === 'function') {
      bridge.onRefresh(function () {
        if (state.saving || state.generating || state.loadingConfig) return;
        if (state.dirty) {
          notify({ tone: 'warning', title: '有未保存的修改，已保留当前编辑' });
          if (state.tab === 'data' || history.loaded) {
            history.stale = true;
            loadHistory();
          }
          return;
        }
        loadConfig();
        if (state.tab === 'data' || history.loaded) {
          history.stale = true;
          loadHistory();
        }
      });
    }
  }

  function cacheDom() {
    var ids = {
      app: 'app',
      appInner: 'app-inner',
      pageNav: 'page-nav',
      configTabs: 'config-tabs',
      panelConfig: 'panel-config',
      panelData: 'panel-data',
      configLoading: 'config-loading',
      configLoadError: 'config-load-error',
      configLoadErrorText: 'config-load-error-text',
      configRetry: 'config-retry',
      configForm: 'config-form',
      modeSelect: 'f-cover_mode',
      styleSelect: 'f-cover_style_base',
      variantSelect: 'f-cover_style_variant',
      directionSelect: 'f-animation_direction',
      triggerEvent: 'f-trigger_event',
      triggerClear: 'trigger-clear',
      delayInput: 'f-delay',
      targetSelector: 'target-selector',
      serverField: 'server-field',
      serverControl: 'server-control',
      serverChips: 'server-chips',
      serverClear: 'server-clear',
      serverMenu: 'server-menu',
      libraryField: 'library-field',
      libraryControl: 'library-control',
      libraryChips: 'library-chips',
      libraryClear: 'library-clear',
      libraryMenu: 'library-menu',
      targetError: 'target-error',
      targetErrorText: 'target-error-text',
      targetRetry: 'target-retry',
      sampleHeading: 'sample-heading',
      sampleNote: 'sample-note',
      sampleButton: 'sample-button',
      sampleImage: 'sample-image',
      sampleBadge: 'sample-badge',
      previewBtn: 'preview-btn',
      previewError: 'preview-error',
      dirtyHint: 'dirty-hint',
      actionMessage: 'action-message',
      generateProgress: 'generate-progress',
      generateProgressText: 'generate-progress-text',
      generateResult: 'generate-result',
      saveBtn: 'save-btn',
      resetBtn: 'reset-btn',
      generateBtn: 'generate-btn',
      coverHistory: 'cover-history',
      historyRefreshTop: 'history-refresh-top',
      historyMain: 'history-main',
      metricGenerated: 'metric-generated',
      metricUploaded: 'metric-uploaded',
      metricPreview: 'metric-preview',
      metricFailed: 'metric-failed',
      historyLimitText: 'history-limit-text',
      batchToggle: 'batch-toggle',
      filterServer: 'filter-server',
      filterLibrary: 'filter-library',
      filterKind: 'filter-kind',
      filterStatus: 'filter-status',
      historyError: 'history-error',
      historyErrorText: 'history-error-text',
      historyRetry: 'history-retry',
      historyBatch: 'history-batch',
      batchSelectAll: 'batch-select-all',
      batchClear: 'batch-clear',
      batchCount: 'batch-count',
      batchDelete: 'batch-delete',
      historyLoading: 'history-loading',
      historyEmpty: 'history-empty',
      historyGallery: 'history-gallery',
      historySentinel: 'history-sentinel',
      historyRefresh: 'history-refresh',
      stylePreviewDialog: 'style-preview-dialog',
      previewDialogTitle: 'preview-dialog-title',
      previewDialogMeta: 'preview-dialog-meta',
      previewScale: 'preview-scale',
      previewClose: 'preview-close',
      previewDialogError: 'preview-dialog-error',
      previewImageWrap: 'preview-image-wrap',
      previewDialogImage: 'preview-dialog-image',
      historyPreviewDialog: 'history-preview-dialog',
      historyPreviewTitle: 'history-preview-title',
      historyPreviewClose: 'history-preview-close',
      historyPreviewImage: 'history-preview-image',
      confirmDialog: 'confirm-dialog',
      confirmIcon: 'confirm-icon',
      confirmTitle: 'confirm-title',
      confirmBody: 'confirm-body',
      confirmCancel: 'confirm-cancel',
      confirmOk: 'confirm-ok',
      cardMenu: 'card-menu',
      toast: 'toast',
      toastTitle: 'toast-title',
      toastDetail: 'toast-detail',
      menuSpacer: 'menu-spacer'
    };
    Object.keys(ids).forEach(function (key) {
      dom[key] = document.getElementById(ids[key]);
    });
    dom.pageTabs = Array.prototype.slice.call(document.querySelectorAll('[data-page-tab]'));
    dom.subTabs = Array.prototype.slice.call(document.querySelectorAll('[data-subtab]'));
    dom.subPanels = Array.prototype.slice.call(document.querySelectorAll('[data-subpanel]'));
    dom.controls = Array.prototype.slice.call(document.querySelectorAll('[data-model]'));
    dom.condFields = Array.prototype.slice.call(document.querySelectorAll('[data-cond]'));
  }

  function boot() {
    cacheDom();
    showSubTab(state.subTab, true);
    showTab('data', true);
    state.model = modelFromConfig({});
    state.config = {};
    state.baseline = JSON.stringify(buildConfig());
    initRemembered(currentStyle());
    bindEvents();
    bindBridgeHooks();
    renderFormValues();
    renderTargets();
    refreshSampleUI();
    updateDirty();
    updateActionButtons();
    clearGenerateResult();
    hideGenerateProgress();
    setFormInert(true);
    scheduleHeight();
    loadConfig();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot, { once: true });
  } else {
    boot();
  }
})();
