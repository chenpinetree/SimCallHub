import clsx from "clsx";
import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, CheckCircle2, Cpu, FlaskConical, Languages, Mic2, Save, ShieldAlert } from "lucide-react";
import { api, type TranslateConfig, type TranslateLanguage, type TranslateSettings } from "../lib/api";
import { Alert, Button, Card, CardBody, CardHeader, Collapsible, Field, Input, Segmented, Select, Spinner, Switch, Textarea, useToast } from "./ui";

const models = [
  { id: "qwen3.8-livetranslate-flash-realtime", name: "Qwen3.8 LiveTranslate", note: "阿里云百炼 · 自动识别 60 种语言，支持 29 种语音输出与实时声音复刻" },
  { id: "doubao-ast-2.0", name: "豆包同声传译 2.0", note: "火山引擎 · 原生 0 样本声音复刻，支持 16 种语种超低延迟双向同传" },
];

const qwenVoices = [
  { id: "Tina", name: "Tina 甜甜（温暖女声 · 默认）" },
  { id: "Cherry", name: "Cherry 芊悦（清亮女声）" },
  { id: "Nofish", name: "Nofish 不吃鱼（个性音色）" },
];

const QWEN_BEIJING_PUBLIC = "wss://dashscope.aliyuncs.com/api-ws/v1/realtime";
const QWEN_SINGAPORE_PUBLIC = "wss://dashscope-intl.aliyuncs.com/api-ws/v1/realtime";
const DOUBAO_ENDPOINT = "wss://openspeech.bytedance.com/api/v4/ast/v2/translate";
const isDoubaoModel = (m: string) => m.includes("doubao") || m.includes("ast");
const isBailianURL = (u: string) => /aliyuncs\.com|alibabacloud\.com/i.test(u);

type EndpointMode = "auto" | "cn-beijing" | "ap-southeast-1" | "custom";
const regionURL = /^wss:\/\/([^./]+)\.(ap-southeast-1|cn-beijing)\.maas\.aliyuncs\.com\/api-ws\/v1\/realtime$/;

const buildRegionURL = (workspace: string, region: "cn-beijing" | "ap-southeast-1") =>
  workspace.trim()
    ? `wss://${workspace.trim()}.${region}.maas.aliyuncs.com/api-ws/v1/realtime`
    : region === "ap-southeast-1"
      ? QWEN_SINGAPORE_PUBLIC
      : QWEN_BEIJING_PUBLIC;

function endpointMode(url: string): EndpointMode {
  if (!url || url === DOUBAO_ENDPOINT) return "auto";
  if (url === QWEN_BEIJING_PUBLIC) return "cn-beijing";
  if (url === QWEN_SINGAPORE_PUBLIC) return "ap-southeast-1";
  const m = url.match(regionURL);
  return m ? (m[2] as EndpointMode) : "custom";
}

function phrasesToText(phrases?: Record<string, string>): string {
  if (!phrases) return "";
  return Object.entries(phrases)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function textToPhrases(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line) continue;
    const idx = line.includes("=") ? line.indexOf("=") : line.indexOf("->");
    if (idx <= 0) continue;
    const sepLen = line[idx] === "=" ? 1 : 2;
    const k = line.slice(0, idx).trim();
    const v = line.slice(idx + sepLen).trim();
    if (k && v) out[k] = v;
  }
  return out;
}

const fields = (d: TranslateConfig): TranslateConfig => ({
  enabled: d.enabled ?? false,
  model: d.model || "qwen3.8-livetranslate-flash-realtime",
  url: d.url || "",
  appId: d.appId || "",
  modelUrls: { ...(d.modelUrls ?? {}) },
  voiceClone: d.voiceClone ?? true,
  cloneFrequency: d.cloneFrequency === "always" ? "always" : "once",
  voice: d.voice || "Cherry",
  ttsResourceId: d.ttsResourceId || "",
  speechRate: d.speechRate ?? 0,
  defaultListenTarget: d.defaultListenTarget || "zh",
  defaultSpeakTarget: d.defaultSpeakTarget || "en",
  defaultSourceLang: d.defaultSourceLang || "auto",
  defaultOrigVolume: d.defaultOrigVolume ?? 0.25,
  defaultTransVolume: d.defaultTransVolume ?? 1.0,
  showSubtitles: d.showSubtitles ?? true,
  phrases: d.phrases ? { ...d.phrases } : {},
});

export function TranslateSection() {
  const toast = useToast();
  const qc = useQueryClient();
  const { data } = useQuery({ queryKey: ["translate"], queryFn: () => api.get<TranslateSettings>("/api/settings/translate") });
  const [form, setForm] = useState<TranslateConfig | null>(null);
  const [modelApiKeys, setModelApiKeys] = useState<Record<string, string | null>>({});
  const [mode, setMode] = useState<EndpointMode>("auto");
  const [workspace, setWorkspace] = useState("");
  const [customModel, setCustomModel] = useState(false);
  const [phrasesText, setPhrasesText] = useState("");
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [testResult, setTestResult] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    if (data && !form) {
      const f = fields(data);
      setForm(f);
      setMode(endpointMode(f.url));
      setWorkspace(f.url.match(regionURL)?.[1] ?? data.workspaceId ?? "");
      setCustomModel(!models.some((m) => m.id === f.model));
      setPhrasesText(phrasesToText(f.phrases));
    }
  }, [data, form]);

  if (!data || !form) {
    return (
      <Card className="flex h-40 items-center justify-center">
        <Spinner />
      </Card>
    );
  }

  const set = (patch: Partial<TranslateConfig>) => {
    setForm((prev) => (prev ? { ...prev, ...patch } : prev));
    setTestResult(null);
  };

  const isDoubao = isDoubaoModel(form.model);
  const langs: TranslateLanguage[] =
    data.supportedLanguages?.[form.model] ??
    data.supportedLanguages?.[isDoubao ? "doubao-ast-2.0" : "qwen3.8-livetranslate-flash-realtime"] ??
    [];

  const pickModel = (model: string) => {
    const nextIsDoubao = isDoubaoModel(model);
    const nextModelUrls = { ...(form.modelUrls ?? {}), [form.model]: form.url };
    let restoredUrl = nextModelUrls[model] ?? "";
    if (nextIsDoubao && isBailianURL(restoredUrl)) restoredUrl = "";
    else if (!nextIsDoubao && restoredUrl.includes("bytedance.com")) restoredUrl = "";
    setMode(endpointMode(restoredUrl));
    setWorkspace(restoredUrl.match(regionURL)?.[1] ?? "");

    const nextLangs =
      data.supportedLanguages?.[model] ??
      data.supportedLanguages?.[nextIsDoubao ? "doubao-ast-2.0" : "qwen3.8-livetranslate-flash-realtime"] ??
      langs;
    const speakTarget = nextLangs.some((l) => l.code === form.defaultSpeakTarget) ? form.defaultSpeakTarget : nextLangs[0]?.code || "en";
    const listenTarget = nextLangs.some((l) => l.code === form.defaultListenTarget) ? form.defaultListenTarget : "zh";
    set({
      model,
      url: restoredUrl,
      modelUrls: nextModelUrls,
      defaultSpeakTarget: speakTarget,
      defaultListenTarget: listenTarget,
      voice: nextIsDoubao ? "" : form.voice || "Cherry",
    });
  };

  const rawDerived = (data.derivedEndpoint || "").split("?")[0];
  const qwenAutoBase = rawDerived && isBailianURL(rawDerived) ? rawDerived : QWEN_BEIJING_PUBLIC;
  const pickMode = (m: EndpointMode) => {
    setMode(m);
    if (m === "auto") set({ url: "" });
    else if (m === "custom") set({ url: form.url || (isDoubao ? DOUBAO_ENDPOINT : qwenAutoBase) });
    else set({ url: buildRegionURL(workspace, m) });
  };
  const changeWorkspace = (id: string) => {
    setWorkspace(id);
    if (mode === "cn-beijing" || mode === "ap-southeast-1") set({ url: buildRegionURL(id, mode) });
  };

  const currentApiKey = modelApiKeys[form.model] ?? null;
  const currentKeyHint =
    data.modelKeyHints?.[form.model] ?? (form.model === data.model && data.hasOwnKey ? data.ownKeyHint : "");
  const hasCurrentOwnKey = !!currentKeyHint;
  const setCurrentApiKey = (v: string | null) => {
    setModelApiKeys((prev) => ({ ...prev, [form.model]: v }));
    setTestResult(null);
  };

  const qwenExplicitUrl = form.url && (customModel || !form.url.includes("bytedance.com")) ? form.url : "";
  const effective = isDoubao
    ? (form.url || DOUBAO_ENDPOINT)
    : (qwenExplicitUrl || qwenAutoBase) + (qwenExplicitUrl.includes("model=") ? "" : `?model=${form.model}`);

  const payload = () => {
    const editedKeys: Record<string, string> = {};
    for (const [m, v] of Object.entries(modelApiKeys)) {
      if (v !== null) editedKeys[m] = v;
    }
    return {
      ...form,
      phrases: textToPhrases(phrasesText),
      modelUrls: { ...(form.modelUrls ?? {}), [form.model]: form.url },
      apiKey: currentApiKey === null ? undefined : currentApiKey,
      modelApiKeys: Object.keys(editedKeys).length > 0 ? editedKeys : undefined,
    };
  };

  const dirty =
    Object.values(modelApiKeys).some((v) => v !== null) ||
    JSON.stringify({ ...form, phrases: textToPhrases(phrasesText) }) !== JSON.stringify(fields(data));

  const save = async () => {
    setBusy("save");
    try {
      const next = await api.put<TranslateSettings>("/api/settings/translate", payload());
      qc.setQueryData(["translate"], next);
      qc.invalidateQueries({ queryKey: ["translate-options"] });
      setForm(fields(next));
      setPhrasesText(phrasesToText(next.phrases));
      setModelApiKeys({});
      toast.ok(next.enabled ? "同声翻译设置已保存" : "设置已保存");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const test = async () => {
    setBusy("test");
    setTestResult(null);
    try {
      const r = await api.post<{ latencyMs: number }>("/api/settings/translate/test", payload());
      setTestResult({ ok: true, text: `连接成功：${form.model}，建连耗时 ${r.latencyMs} ms` });
    } catch (e) {
      setTestResult({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="space-y-5">
      <Card glow={form.enabled}>
        <CardHeader
          icon={Languages}
          title="通话实时同声翻译"
          subtitle="通话时自动识别对方语言并实时翻译，同时将你说的话模仿你的音色翻译为对方语言"
          action={<Switch checked={form.enabled} onChange={(v) => set({ enabled: v })} label="允许在通话栏快捷开启" />}
        />
        <CardBody className="space-y-4">
          {data.problem && !dirty && (
            <Alert tone="warn" title="还不能开始翻译">
              {data.problem}
            </Alert>
          )}

          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="对方语音翻译为（默认听译语言）" hint="打开通话同声翻译后，默认自动识别对方语言并翻译成该语言">
              <Select value={form.defaultListenTarget} onChange={(e) => set({ defaultListenTarget: e.target.value })}>
                {langs.map((l) => (
                  <option key={l.code} value={l.code}>
                    {l.name} ({l.code})
                  </option>
                ))}
              </Select>
            </Field>
            <Field label="我方语音翻译为（默认对方语言）" hint="对方只会听到模型模仿你音色翻译后的语音，不会听到原声">
              <Select value={form.defaultSpeakTarget} onChange={(e) => set({ defaultSpeakTarget: e.target.value })}>
                {langs.map((l) => (
                  <option key={l.code} value={l.code}>
                    {l.name} ({l.code})
                  </option>
                ))}
              </Select>
            </Field>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={`默认对方原声音量（${Math.round(form.defaultOrigVolume * 100)}%）`} hint="通话时仍可在通话控制面板拖动滑块实时微调">
              <input
                type="range"
                min={0}
                max={100}
                value={Math.round(form.defaultOrigVolume * 100)}
                onChange={(e) => set({ defaultOrigVolume: Number(e.target.value) / 100 })}
                className="w-full accent-accent"
              />
            </Field>
            <Field label={`默认同声翻译音量（${Math.round(form.defaultTransVolume * 100)}%）`} hint="建议保持 80%–100%，原声调低至 20%–30% 听感最清晰">
              <input
                type="range"
                min={0}
                max={100}
                value={Math.round(form.defaultTransVolume * 100)}
                onChange={(e) => set({ defaultTransVolume: Number(e.target.value) / 100 })}
                className="w-full accent-accent"
              />
            </Field>
          </div>

          <div className="flex items-start justify-between gap-4">
            <div>
              <p className="text-sm font-medium">开启同声翻译时默认展开实时双语字幕</p>
              <p className="mt-0.5 text-xs text-muted">字幕显示在通话栏上方，支持通话中随时折叠或展开</p>
            </div>
            <Switch checked={form.showSubtitles} onChange={(v) => set({ showSubtitles: v })} label="默认展开双语字幕" />
          </div>

          <Collapsible
            icon={Cpu}
            title="模型与接口"
            subtitle={`${
              customModel
                ? `自定义 · ${form.model || "未填模型"} · ${form.url ? "自定义地址" : "未填地址"}`
                : `${models.find((m) => m.id === form.model)?.name ?? form.model} · ${
                    isDoubao
                      ? mode === "auto"
                        ? "火山引擎官方默认"
                        : "自定义地址"
                      : { auto: "跟随智能分类", "cn-beijing": "华北2（北京）", "ap-southeast-1": "新加坡（国际站）", custom: "自定义地址" }[mode]
                  }`
            }${currentApiKey === null && hasCurrentOwnKey ? " · 已配独立 API Key" : ""}`}
            defaultOpen={true}
          >
            <div className="space-y-2">
              <div className="text-[13px] font-medium">实时同声翻译模型</div>
              <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {models.map((m) => {
                  const active = !customModel && form.model === m.id;
                  const hasModelKey = modelApiKeys[m.id] !== undefined ? !!modelApiKeys[m.id] : !!data.modelKeyHints?.[m.id];
                  return (
                    <button
                      key={m.id}
                      type="button"
                      onClick={() => {
                        setCustomModel(false);
                        pickModel(m.id);
                      }}
                      className={clsx("rounded-2xl px-3.5 py-3 text-left ring-1 transition", active ? "bg-accent/10 ring-accent/50" : "bg-panel-2 ring-line hover:ring-line-strong")}
                    >
                      <div className="flex items-center justify-between gap-2 text-sm font-medium">
                        <span className="truncate">{m.name}</span>
                        <span className="flex shrink-0 items-center gap-1.5">
                          {hasModelKey && <span className="rounded-md bg-ok/12 px-1.5 py-0.5 text-[10px] font-medium text-ok">已配 Key</span>}
                          {active && <CheckCircle2 className="size-4 text-accent" />}
                        </span>
                      </div>
                      <div className="mt-0.5 text-[11px] text-muted">{m.note}</div>
                    </button>
                  );
                })}
                <button
                  type="button"
                  onClick={() => setCustomModel(true)}
                  className={clsx("rounded-2xl px-3.5 py-3 text-left ring-1 transition", customModel ? "bg-accent/10 ring-accent/50" : "bg-panel-2 ring-line hover:ring-line-strong")}
                >
                  <div className="flex items-center justify-between gap-2 text-sm font-medium">
                    自定义
                    {customModel && <CheckCircle2 className="size-4 shrink-0 text-accent" />}
                  </div>
                  <div className="mt-0.5 text-[11px] text-muted">填写其他实时翻译模型与接口地址</div>
                </button>
              </div>
            </div>

            {customModel ? (
              <>
                <Field label="WebSocket 地址" hint="填写兼容实时同声翻译协议的 WebSocket 接口地址（以 wss:// 开头）">
                  <Input
                    value={form.url}
                    onChange={(e) => set({ url: e.target.value.trim() })}
                    placeholder="wss://dashscope.aliyuncs.com/api-ws/v1/realtime"
                    className="font-mono text-xs"
                  />
                  {form.url && <p className="mt-1 font-mono text-[11px] break-all text-subtle">实际连接：{effective}</p>}
                </Field>
                <Field label="模型名称" hint="填写目标实时翻译模型 ID，如 qwen3.8-livetranslate-flash-realtime 或 doubao-ast-2.0">
                  <Input
                    value={form.model}
                    onChange={(e) => set({ model: e.target.value.trim() })}
                    placeholder="qwen3.8-livetranslate-flash-realtime"
                    className="font-mono"
                  />
                </Field>
              </>
            ) : (
              <div className="space-y-2">
                <div className="text-[13px] font-medium">接口地址</div>
                <Segmented
                  size="sm"
                  value={isDoubao ? (mode === "custom" ? "custom" : "auto") : mode}
                  onChange={pickMode}
                  options={
                    isDoubao
                      ? [
                          { value: "auto", label: "火山引擎官方默认" },
                          { value: "custom", label: "自定义地址" },
                        ]
                      : [
                          { value: "auto", label: "跟随智能分类" },
                          { value: "cn-beijing", label: "华北2（北京）" },
                          { value: "ap-southeast-1", label: "新加坡（国际站）" },
                          { value: "custom", label: "自定义" },
                        ]
                  }
                />
                {!isDoubao && (mode === "ap-southeast-1" || mode === "cn-beijing") && (
                  <Field
                    label="业务空间 ID（可选）"
                    hint="在百炼控制台的“业务空间”里查看，形如 ws-xxxxxxxx。北京和新加坡的业务空间和 API Key 不通用"
                  >
                    <Input
                      value={workspace}
                      onChange={(e) => changeWorkspace(e.target.value.trim())}
                      placeholder="留空使用公共域名，可选填 ws-xxxxxxxx"
                      className="font-mono"
                    />
                  </Field>
                )}
                {mode === "custom" && (
                  <Input
                    value={form.url}
                    onChange={(e) => set({ url: e.target.value.trim() })}
                    placeholder={isDoubao ? DOUBAO_ENDPOINT : QWEN_BEIJING_PUBLIC}
                    className="font-mono text-xs"
                  />
                )}
                <p className="font-mono text-[11px] break-all text-subtle">实际连接：{effective}</p>
              </div>
            )}

            {isDoubao && !customModel && (
              <Field
                label="APP ID（旧版控制台鉴权选填）"
                hint="使用「豆包语音新版控制台 → API Key 管理」的 API Key 时请留空；若使用旧版控制台的 Access Token，请在此填写对应应用的 APP ID（且需确保该应用已开通“豆包同声传译大模型”）"
              >
                <Input
                  value={form.appId ?? ""}
                  onChange={(e) => set({ appId: e.target.value.trim() })}
                  placeholder="新版 API Key 留空；旧版控制台填写 APP ID，如 9331216694"
                  className="font-mono"
                />
              </Field>
            )}

            <Field
              label={isDoubao && form.appId ? "Access Token（旧版控制台 · 独立保存）" : "API Key（当前模型独立保存）"}
              hint={
                currentApiKey === null && hasCurrentOwnKey
                  ? `已为当前模型单独保存：${currentKeyHint}。每个模型独立加密保存，切换模型互不影响。`
                  : isDoubao
                    ? form.appId
                      ? "请填写该 APP ID 对应的旧版控制台 Access Token（请求头将使用 X-Api-App-Id + X-Api-Access-Key + X-Api-Resource-Id: volc.service_type.10053）。"
                      : "仅用于豆包同声传译 2.0，请填写「豆包语音新版控制台 → API Key 管理」中的 API Key（注意：不是火山方舟 Ark Key，且所在项目须已开通“豆包同声传译大模型”）。"
                    : data.hasSharedKey
                      ? "每个模型独立保存专属 API Key（切换模型互不影响）。留空时将回退使用“智能分类”里的百炼 Key。"
                      : "每个模型独立保存专属 API Key（切换模型互不影响）。请填写该模型对应的阿里云百炼 API Key。"
              }
            >
              {currentApiKey === null && hasCurrentOwnKey ? (
                <div className="flex gap-2">
                  <Input value={currentKeyHint} disabled className="font-mono" />
                  <Button onClick={() => setCurrentApiKey("")}>更换</Button>
                </div>
              ) : (
                <div className="flex gap-2">
                  <Input
                    type="password"
                    value={currentApiKey ?? ""}
                    onChange={(e) => setCurrentApiKey(e.target.value)}
                    placeholder={!isDoubao && data.hasSharedKey ? "留空：回退使用智能分类的百炼 Key" : "sk-..."}
                    className="font-mono"
                    autoComplete="off"
                  />
                  {currentApiKey !== null && (
                    <Button variant="ghost" onClick={() => setCurrentApiKey(null)}>
                      取消
                    </Button>
                  )}
                </div>
              )}
            </Field>
          </Collapsible>

          <Collapsible
            icon={Mic2}
            title="音色复刻与语种特性"
            subtitle={form.voiceClone ? "实时声音复刻已开启（模仿说话者音色）" : `使用固定音色：${form.voice || "默认"}`}
          >
            <div className="flex items-start justify-between gap-4">
              <div>
                <p className="text-sm font-medium">实时模仿说话者音色（声音复刻）</p>
                <p className="mt-0.5 text-xs text-muted">
                  {isDoubao
                    ? "豆包同声传译 2.0 默认在 S2S 模式下实时 0 样本复刻说话人音色（支持 16 种目标语种）"
                    : "千问支持从通话语音中实时提取并复刻说话人音色（单人通话推荐“提取一次”，多人交替推荐“每次更新”）"}
                </p>
              </div>
              <Switch checked={form.voiceClone} onChange={(v) => set({ voiceClone: v })} label="声音复刻" />
            </div>

            {!isDoubao && form.voiceClone && (
              <Field label="千问声音复刻频率">
                <Segmented
                  size="sm"
                  value={form.cloneFrequency}
                  onChange={(v) => set({ cloneFrequency: v as "once" | "always" })}
                  options={[
                    { value: "once", label: "首次提取（推荐 · 电话单人更稳）" },
                    { value: "always", label: "每次更新（适合多人轮流发言）" },
                  ]}
                />
              </Field>
            )}

            {!form.voiceClone && (
              <div className="grid gap-4 sm:grid-cols-2">
                {isDoubao ? (
                  <>
                    <Field label="固定音色 ID（speaker_id）" hint="关闭声音复刻时需指定火山引擎音色 ID">
                      <Input value={form.voice} onChange={(e) => set({ voice: e.target.value.trim() })} placeholder="zh_female_..." className="font-mono" />
                    </Field>
                    <Field label="TTS 资源 ID" hint="如 seed-tts-2.0 / seed-tts-1.0">
                      <Input value={form.ttsResourceId} onChange={(e) => set({ ttsResourceId: e.target.value.trim() })} placeholder="seed-tts-2.0" className="font-mono" />
                    </Field>
                  </>
                ) : (
                  <Field label="千问固定音色">
                    <Select value={form.voice} onChange={(e) => set({ voice: e.target.value })}>
                      {qwenVoices.map((v) => (
                        <option key={v.id} value={v.id}>
                          {v.name}
                        </option>
                      ))}
                    </Select>
                  </Field>
                )}
              </div>
            )}

            {isDoubao && (
              <div className="grid gap-4 sm:grid-cols-2">
                <Field label="默认对方源语言" hint="豆包仅在源/目一方为中或英时支持中英自动识别(auto)；如对方讲日/韩/法等非中英语种请在此指定或通话中切换">
                  <Select value={form.defaultSourceLang} onChange={(e) => set({ defaultSourceLang: e.target.value })}>
                    <option value="auto">中英混合自动识别 (auto)</option>
                    {langs.map((l) => (
                      <option key={l.code} value={l.code}>
                        {l.name} ({l.code})
                      </option>
                    ))}
                  </Select>
                </Field>
                <Field label={`豆包输出语速（${form.speechRate}，0 为原速）`} hint="范围 -50（0.5 倍速）到 100（2.0 倍速）">
                  <input
                    type="range"
                    min={-50}
                    max={100}
                    value={form.speechRate}
                    onChange={(e) => set({ speechRate: Number(e.target.value) })}
                    className="w-full accent-accent"
                  />
                </Field>
              </div>
            )}

            {!isDoubao && (
              <Field label="专业术语 / 热词词典（可选）" hint="每行一条“原文=译文”，例如：SimCallHub=SimCallHub">
                <Textarea
                  rows={3}
                  value={phrasesText}
                  onChange={(e) => setPhrasesText(e.target.value)}
                  placeholder={"人工智能=Artificial Intelligence\n验证码=verification code"}
                  className="font-mono text-xs"
                />
              </Field>
            )}
          </Collapsible>

          {testResult && (
            <Alert tone={testResult.ok ? "ok" : "bad"} title={testResult.ok ? "连接成功" : "连接失败"} icon={testResult.ok ? Check : ShieldAlert}>
              {testResult.text}
            </Alert>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
            <Button icon={FlaskConical} loading={busy === "test"} disabled={busy !== null} onClick={test}>
              测试连接
            </Button>
            <Button variant="primary" icon={Save} loading={busy === "save"} disabled={busy !== null || !dirty} onClick={save}>
              保存设置
            </Button>
          </div>
        </CardBody>
      </Card>
    </div>
  );
}
