#!/usr/bin/env python3
"""Render the feature table: every feature flag of m7gtw in one Excel workbook,
with what it does, its dependencies, its defaults, the basic set to run the
gateway, and, when comparison data is present, what each reference gateway
offers and in which tier.

One big table with every feature, kept current as flags are added: it is run
again after every merge that adds or changes a flag (AGENTS.md, working
rules).

Sources, none hand-copied:
- the flag catalog: `go run ./cmd/edition -flags` (or --flags-json FILE);
- what each flag does and its documentation page: the flag blocks in docs/
  (the same reader as scripts/render-feature-flags.py);
- the shipped values: config/gateway.yaml;
- the comparison (optional, outside Git): a folder with `_manifest.json`
  ({"compared_on", "compared_ids", "gateways": [{"file", "name", "licence"}]})
  and one JSON per gateway ({"features": {id: {"tier", "note", "src"}},
  "extras": [{"name", "what", "tier", "src"}], "checked"}). A flag missing
  from `compared_ids` is marked as not compared yet.
- the providers (optional, outside Git): `providers/` inside the comparison
  folder, with `_canonical.json` ({preset id: vendor slug}) and one JSON per
  gateway ({"gateway", "source", "providers": [{"name", "vendor", "tier"}]});
  m7gtw's presets come from `go run ./cmd/edition -providers`. A preset with
  no vendor in `_canonical.json` is listed as not classified yet.

Written with the standard library only (zipfile + SpreadsheetML), so it needs
nothing installed.
"""
import argparse
import importlib.util
import json
import re
import subprocess
import sys
import zipfile
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parent.parent

# The smallest useful single-machine gateway: call models with a virtual key,
# measure streams, see usage and logs, manage providers and models in the
# console. A proposal of 2026-11-29, open to review; their dependencies are
# added below.
BASIC = ["chat_completions", "stream_usage", "ui", "team_management", "identity_management", "usage_analytics",
         "request_logs", "provider_management", "admin_model_editor", "provider_presets", "model_test",
         "emergency_stop", "wildcard_aliases", "docs_site"]
TIER = {"OSS": "OSS", "Enterprise": "Enterprise", "Cloud": "Cloud (pago, hospedado)"}


def flag_sources(flags_json):
    spec = importlib.util.spec_from_file_location("rff", ROOT / "scripts" / "render-feature-flags.py")
    rff = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(rff)
    return rff.catalog(flags_json), rff.shipped(), rff.blocks()


def load_compare(folder):
    manifest = folder / "_manifest.json"
    if not manifest.exists():
        return None, []
    m = json.loads(manifest.read_text(encoding="utf-8"))
    gws = []
    for g in m["gateways"]:
        data = json.loads((folder / g["file"]).read_text(encoding="utf-8"))
        gws.append({"name": g["name"], "licence": g.get("licence", ""), **data})
    return m, gws


def provider_sources(folder, gws_manifest):
    pdir = folder / "providers"
    canon_file = pdir / "_canonical.json"
    if not canon_file.exists():
        return None
    done = subprocess.run(["go", "run", "./cmd/edition", "-providers"], cwd=ROOT, capture_output=True, text=True, check=False)
    if done.returncode != 0:
        sys.exit(f"render-feature-table: go run ./cmd/edition -providers failed:\n{done.stderr.strip()}")
    presets = json.loads(done.stdout)
    # A provider can also be reached through a native protocol with no preset
    # (Runway, SageMaker, OCI...): list those protocols as entries of their own.
    src = (ROOT / "internal" / "config" / "provider_protocols.go").read_text(encoding="utf-8")
    body = src[src.index("providerProtocols = [...]string{"):]
    protocols = re.findall(r'"([a-z_]+)"', body[: body.index("}")])
    covered = {p.get("protocol") for p in presets}
    presets += [{"id": f"protocol:{p}", "name": f"{p} (native protocol, no preset)", "protocol": p} for p in protocols if p not in covered]
    canon = json.loads(canon_file.read_text(encoding="utf-8"))
    gws = []
    for g in gws_manifest:
        f = pdir / g["file"]
        if f.exists():
            gws.append({"name": g["name"], **json.loads(f.read_text(encoding="utf-8"))})
    return presets, canon, gws


def col(n):
    s = ""
    while n:
        n, r = divmod(n - 1, 26)
        s = chr(65 + r) + s
    return s


def sheet(rows, widths, wrap=(), freeze_col=True):
    out = ['<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">',
           f'<sheetViews><sheetView workbookViewId="0"><pane xSplit="{1 if freeze_col else 0}" ySplit="1" topLeftCell="{"B2" if freeze_col else "A2"}" activePane="bottomRight" state="frozen"/></sheetView></sheetViews>',
           "<cols>" + "".join(f'<col min="{i + 1}" max="{i + 1}" width="{w}" customWidth="1"/>' for i, w in enumerate(widths)) + "</cols><sheetData>"]
    for ri, row in enumerate(rows, 1):
        out.append(f'<row r="{ri}">')
        for ci, v in enumerate(row, 1):
            if v in ("", None):
                continue
            style = 1 if ri == 1 else 2 if ci in wrap else 3 if v == "OSS" else 4 if v == "Enterprise" else 5 if str(v).startswith("Cloud") else 0
            if isinstance(v, int):
                out.append(f'<c r="{col(ci)}{ri}" s="{style}"><v>{v}</v></c>')
            else:
                out.append(f'<c r="{col(ci)}{ri}" s="{style}" t="inlineStr"><is><t xml:space="preserve">{escape(str(v))}</t></is></c>')
        out.append("</row>")
    out.append("</sheetData>")
    if rows:
        out.append(f'<autoFilter ref="A1:{col(len(rows[0]))}{len(rows)}"/>')
    out.append("</worksheet>")
    return "".join(out)


STYLES = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
          '<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Calibri"/></font></fonts>'
          '<fills count="6"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill>'
          '<fill><patternFill patternType="solid"><fgColor rgb="FF066778"/></patternFill></fill>'
          '<fill><patternFill patternType="solid"><fgColor rgb="FFD6F5E3"/></patternFill></fill>'
          '<fill><patternFill patternType="solid"><fgColor rgb="FFFDE7C8"/></patternFill></fill>'
          '<fill><patternFill patternType="solid"><fgColor rgb="FFDCE6FB"/></patternFill></fill></fills>'
          '<borders count="1"><border/></borders><cellStyleXfs count="1"><xf/></cellStyleXfs><cellXfs count="6"><xf/>'
          '<xf fontId="1" fillId="2" applyFont="1" applyFill="1"><alignment wrapText="1" vertical="center"/></xf>'
          '<xf applyAlignment="1"><alignment wrapText="1" vertical="top"/></xf>'
          '<xf fillId="3" applyFill="1"/><xf fillId="4" applyFill="1"/><xf fillId="5" applyFill="1"/></cellXfs></styleSheet>')


def write_xlsx(path, sheets):
    n = len(sheets)
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("[Content_Types].xml", '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>' + "".join(f'<Override PartName="/xl/worksheets/sheet{i}.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>' for i in range(1, n + 1)) + "</Types>")
        z.writestr("_rels/.rels", '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>')
        z.writestr("xl/workbook.xml", '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>' + "".join(f'<sheet name="{escape(name)}" sheetId="{i}" r:id="rId{i}"/>' for i, (name, _) in enumerate(sheets, 1)) + "</sheets></workbook>")
        z.writestr("xl/_rels/workbook.xml.rels", '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">' + "".join(f'<Relationship Id="rId{i}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet{i}.xml"/>' for i in range(1, n + 1)) + f'<Relationship Id="rId{n + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/></Relationships>')
        z.writestr("xl/styles.xml", STYLES)
        for i, (_, xml) in enumerate(sheets, 1):
            z.writestr(f"xl/worksheets/sheet{i}.xml", xml)


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--flags-json", help="the output of go run ./cmd/edition -flags, instead of running it")
    ap.add_argument("--compare", help="folder with the comparison data (optional)")
    ap.add_argument("--out", required=True, help="the workbook to write")
    # A Community / Enterprise proposal (outside Git), shown for review flag
    # by flag when given.
    ap.add_argument("--proposal", help="the edition proposal JSON (optional)")
    args = ap.parse_args()

    flags, ship, found = flag_sources(args.flags_json)
    by_id = {f["id"]: f for f in flags}
    missing = [b for b in BASIC if b not in by_id]
    if missing:
        sys.exit(f"render-feature-table: the basic set names flags the catalog does not know: {', '.join(missing)}")
    rev = {f["id"]: [] for f in flags}
    for f in flags:
        for r in f["requires"]:
            rev[r].append(f["id"])

    def dependents(i, seen=None):
        seen = set() if seen is None else seen
        for r in rev[i]:
            if r not in seen:
                seen.add(r)
                dependents(r, seen)
        return seen

    CLASS = {"free": "Livre: mesmos dados ligada ou desligada", "integrity_on": "Integridade: manter ligada",
             "integrity_off": "Integridade: manter desligada", "integrity_after_use": "Integridade: não desligar depois de usar",
             "untested": "Não testada: precisa de configuração própria"}

    def closure(i, seen=None):
        seen = set() if seen is None else seen
        for r in by_id[i]["requires"]:
            if r not in seen:
                seen.add(r)
                closure(r, seen)
        return seen

    basic = set(BASIC)
    for b in BASIC:
        basic |= closure(b)
    manifest, gws = load_compare(Path(args.compare)) if args.compare else (None, [])
    proposal_path = Path(args.proposal) if args.proposal else None
    proposal = json.loads(proposal_path.read_text())["flags"] if proposal_path and proposal_path.is_file() else {}
    # The official edition is the code's (adopted 2026-12-01); the
    # proposal only adds the reason given when it was proposed.
    official = {f["id"]: {"community": "Community", "enterprise": "Enterprise"}.get(f.get("edition", ""), "") for f in flags}
    edition = lambda i: official.get(i, "") + (f" · {proposal[i]['why']}" if i in proposal and official.get(i) else "")
    compared = set(manifest["compared_ids"]) if manifest else set()
    yn = lambda b: "Sim" if b else "Não"
    clean = lambda t: re.sub(r"[`*]", "", t or "")

    head = ["Feature (flag)", "Grupo", "O que faz", "Depende de (direto)", "Depende de uma destas", "Depende de (todas, em cadeia)", "Exigida por",
            "Exigida por (todas, em cadeia)", "Ligada sem configurar (padrão do código)", "Ligada no gateway.yaml entregue",
            "Integridade do dado", "Risco ao mudar", "Evidência da classe", "Muda sem reiniciar",
            "Básica para rodar (one-shot)", "Edição m7gtw (oficial, em refinamento)", "Página da doc"]
    if gws:
        head += ["Comparada com os gateways"] + [g["name"] for g in gws]
    rows = []
    for f in sorted(flags, key=lambda x: (x["group"], x["id"])):
        page, block = found[f["id"]][0]
        integ = f.get("integrity") or {}
        fallback = yn(f["fallback"]) + (" (Sim com banco de dados)" if integ.get("needs_database") else "")
        r = [f["id"], f["group"], clean(block["What it does"] or f["description"]), ", ".join(f["requires"]),
             "; ".join(" ou ".join(g) for g in f.get("requires_any") or []),
             ", ".join(sorted(closure(f["id"]))), ", ".join(sorted(rev[f["id"]])), ", ".join(sorted(dependents(f["id"]))),
             fallback, yn(ship.get(f["id"], False)), CLASS.get(integ.get("class"), "Sem classe"), integ.get("risk", ""),
             integ.get("evidence", ""), yn(f["runtime"]), yn(f["id"] in basic), edition(f["id"]), f"docs/{page}"]
        if gws:
            r.append(f"Sim ({manifest['compared_on']})" if f["id"] in compared else "Não (flag nova)")
            for g in gws:
                e = g["features"].get(f["id"])
                r.append(TIER.get(e["tier"], e["tier"]) if e else "")
        rows.append(r)
    extras, evidence, summary = [], [], []
    for gi, g in enumerate(gws):
        for x in g.get("extras", []):
            r = [f"[{g['name']}] {x['name']}", "Só nos outros", x["what"]] + [""] * (len(head) - 3)
            r[len(head) - len(gws) + gi] = TIER.get(x["tier"], x["tier"])
            extras.append(r)
        for fid, e in sorted(g["features"].items()):
            evidence.append([g["name"], fid, TIER.get(e["tier"], e["tier"]), e.get("note", ""), e.get("src", "")])
        for x in g.get("extras", []):
            evidence.append([g["name"], "(extra) " + x["name"], TIER.get(x["tier"], x["tier"]), x["what"], x.get("src", "")])
        tiers = [e["tier"] for e in g["features"].values()]
        summary.append([g["name"], g["licence"], len(g["features"]), tiers.count("OSS"), tiers.count("Enterprise"),
                        tiers.count("Cloud"), len(g.get("extras", [])), g.get("checked", "")])
    summary.append(["m7gtw", "a decidir", len(flags), "", "", "", "", f"{len(flags)} flags do código; {len(flags) - len(compared & set(by_id))} ainda não comparadas"])

    legend = [["Coluna", "Significado"],
              ["Depende de (direto)", "Flags que o código exige ligadas junto; o gateway recusa a configuração sem elas"],
              ["Depende de (todas, em cadeia)", "As dependências das dependências, até o fim"],
              ["Depende de uma destas", "Basta uma das flags do grupo ligada (por exemplo budget_limits ou tpm_limits); o gateway recusa a configuração sem nenhuma"],
              ["Exigida por", "Flags que dependem desta"],
              ["Exigida por (todas, em cadeia)", "Tudo o que deixa de funcionar se esta for desligada: quem depende dela, e quem depende desses"],
              ["Integridade do dado", "Classe medida por teste real (scripts/flag-integrity-audit.py), nunca pela descrição: livre, manter ligada, manter desligada, não desligar depois de usar, ou não testada"],
              ["Risco ao mudar", "O que acontece com os dados se a flag sair do valor seguro; o gateway avisa no log e no console"],
              ["Evidência da classe", "O teste que deu a classe: o que foi gravado com a flag ligada e desligada"],
              ["Ligada sem configurar", "O valor do código quando a flag não aparece no YAML"],
              ["Ligada no gateway.yaml entregue", "O valor no perfil que vem com o gateway"],
              ["Muda sem reiniciar", "Pode ser trocada no console ou na API com feature_management ligada"],
              ["Básica para rodar (one-shot)", "O mínimo para um gateway útil numa máquina: chamar modelos com chave virtual, ver uso e logs, gerenciar provedores e modelos no console (proposta do integrador, para o dono revisar)"],
              ["Edição m7gtw (oficial, em refinamento)", "A edição oficial de cada flag, do código (internal/config/feature_editions.go, adotada pelo dono em 2026-12-01), com o motivo dado na proposta"],
              ["Comparada com os gateways", "Não (flag nova): a flag surgiu depois da última comparação e as colunas dos gateways ainda não a avaliaram"],
              ["OSS / Enterprise / Cloud", "Edição gratuita auto-hospedada / só com licença paga / só no serviço gerenciado pago"],
              ["(vazio)", "O gateway não tem a feature, ou a doc não mostrou"],
              ["Linhas 'Só nos outros'", "Capacidades de um gateway que nenhuma flag do m7gtw cobre"],
              ["Gerado por", "scripts/render-feature-table.py, a partir do código, das docs e dos dados de comparação"]]
    sheets = [("Tabelão", sheet([head] + rows + extras, [34, 14, 70, 26, 30, 30, 12, 12, 11, 12, 40 if proposal else 14, 26] + ([14] + [13] * len(gws) if gws else []), wrap=(3, 11) if proposal else (3,))),
              ("Básicas one-shot", sheet([["Feature", "Grupo", "O que faz", "Depende de", "Por quê"]] + [[i, by_id[i]["group"], clean(found[i][0][1]["What it does"] or by_id[i]["description"]), ", ".join(by_id[i]["requires"]), "escolhida" if i in BASIC else "dependência"] for i in sorted(basic)], [28, 14, 80, 30, 14], wrap=(3,)))]
    if proposal:
        ent = sorted(i for i in proposal if proposal[i]["edition"] == "Enterprise" and i in by_id)
        com = len([i for i in proposal if proposal[i]["edition"] == "Community" and i in by_id])
        prows = [["Feature (flag)", "Grupo", "Edição proposta", "Por quê", "O que faz"]]
        prows += [[i, by_id[i]["group"], "Enterprise", proposal[i]["why"], clean(found[i][0][1]["What it does"] or by_id[i]["description"])] for i in ent]
        prows += [["", "", "", "", ""], [f"Total: {com} Community, {len(ent)} Enterprise", "", "", "Proposta do integrador, para o dono revisar flag por flag", ""]]
        sheets.append(("Proposta Enterprise", sheet(prows, [34, 14, 14, 60, 80], wrap=(4, 5))))
    if gws:
        sheets.append(("Resumo por gateway", sheet([["Gateway", "Licença do núcleo", "Features do m7gtw que tem", "OSS", "Enterprise", "Cloud (pago, hospedado)", "Extras (só ele)", "Verificado em"]] + summary, [20, 40, 14, 8, 11, 14, 12, 70], wrap=(2, 8), freeze_col=False)))
        sheets.append(("Evidências", sheet([["Gateway", "Feature m7gtw", "Tier", "Nome no gateway", "Fonte"]] + evidence, [18, 34, 14, 50, 60], wrap=(4,), freeze_col=False)))
    prov = provider_sources(Path(args.compare), manifest["gateways"] if manifest else []) if args.compare else None
    if prov:
        presets, canon, pgws = prov
        by_vendor = {}
        unclassified = []
        for pr in presets:
            v = canon.get(pr["id"])
            if not v:
                unclassified.append(pr["name"])
                v = "(not classified yet)"
            by_vendor.setdefault(v, []).append(pr["name"])
        vendors = set(by_vendor)
        tiers = []
        for g in pgws:
            t = {}
            for item in g.get("providers", []):
                v = item.get("vendor") or item.get("name")
                vendors.add(v)
                t[v] = TIER.get(item.get("tier", "OSS"), item.get("tier", "OSS"))
            tiers.append(t)
        prow = [["Provedor (vendor)", "m7gtw", "Presets do m7gtw", "Quantos gateways do bench têm"] + [g["name"] for g in pgws]]
        for v in sorted(vendors, key=lambda x: (x.startswith("("), x)):
            have = [t.get(v, "") for t in tiers]
            prow.append([v, "Sim" if v in by_vendor else "", ", ".join(by_vendor.get(v, [])), sum(1 for h in have if h)] + have)
        sheets.insert(1, ("Provedores", sheet(prow, [30, 9, 60, 14] + [13] * len(pgws), wrap=(3,))))
        ours = set(by_vendor) - {"(not classified yet)"}
        psum = [["Gateway", "Provedores", "Que o m7gtw também tem", "Que o m7gtw não tem", "Só ele tem (nenhum outro, nem o m7gtw)", "Fonte"]]
        psum.append(["m7gtw", len(ours), "", "", len([v for v in ours if not any(v in t for t in tiers)]), f"{sum(1 for x in presets if not x['id'].startswith('protocol:'))} presets e {sum(1 for x in presets if x['id'].startswith('protocol:'))} protocolos nativos sem preset"])
        for g, t in zip(pgws, tiers):
            others = [u for u in tiers if u is not t]
            psum.append([g["name"], len(t), len(set(t) & ours), len(set(t) - ours), len([v for v in t if v not in ours and not any(v in u for u in others)]), g.get("source", "")])
        sheets.insert(2, ("Provedores — resumo", sheet(psum, [20, 11, 14, 14, 18, 80], wrap=(6,), freeze_col=False)))
    sheets.append(("Legenda", sheet(legend, [34, 110], wrap=(2,), freeze_col=False)))
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    write_xlsx(out, sheets)
    new = len(set(by_id) - compared) if gws else len(by_id)
    print(f"wrote {out.relative_to(ROOT) if out.is_relative_to(ROOT) else out}: {len(flags)} flags, {len(basic)} basic, {len(gws)} gateways, {len(extras)} extras, {new} not compared yet")
    return 0


if __name__ == "__main__":
    sys.exit(main())
