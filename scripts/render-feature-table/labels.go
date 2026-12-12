package main

var basicFlags = []string{"chat_completions", "stream_usage", "ui", "team_management", "identity_management", "usage_analytics", "request_logs", "provider_management", "admin_model_editor", "provider_presets", "model_test", "emergency_stop", "wildcard_aliases", "docs_site"}
var headings = row{"Feature (flag)", "Grupo", "O que faz", "Depende de (direto)", "Depende de uma destas", "Depende de (todas, em cadeia)", "Exigida por", "Exigida por (todas, em cadeia)", "Ligada sem configurar (padrão do código)", "Ligada no gateway.yaml entregue", "Integridade do dado", "Risco ao mudar", "Evidência da classe", "Muda sem reiniciar", "Básica para rodar (one-shot)", "Edição m7gtw (oficial, em refinamento)", "Página da doc"}
var classes = map[string]string{"free": "Livre: mesmos dados ligada ou desligada", "integrity_on": "Integridade: manter ligada", "integrity_off": "Integridade: manter desligada", "integrity_after_use": "Integridade: não desligar depois de usar", "untested": "Não testada: precisa de configuração própria"}
var legend = []row{
	{"Coluna", "Significado"},
	{"Depende de (direto)", "Flags que o código exige ligadas junto; o gateway recusa a configuração sem elas"},
	{"Depende de (todas, em cadeia)", "As dependências das dependências, até o fim"},
	{"Depende de uma destas", "Basta uma das flags do grupo ligada (por exemplo budget_limits ou tpm_limits); o gateway recusa a configuração sem nenhuma"},
	{"Exigida por", "Flags que dependem desta"},
	{"Exigida por (todas, em cadeia)", "Tudo o que deixa de funcionar se esta for desligada: quem depende dela, e quem depende desses"},
	{"Integridade do dado", "Classe medida por teste real (scripts/flag-integrity-audit.py), nunca pela descrição: livre, manter ligada, manter desligada, não desligar depois de usar, ou não testada"},
	{"Risco ao mudar", "O que acontece com os dados se a flag sair do valor seguro; o gateway avisa no log e no console"},
	{"Evidência da classe", "O teste que deu a classe: o que foi gravado com a flag ligada e desligada"},
	{"Ligada sem configurar", "O valor do código quando a flag não aparece no YAML"},
	{"Ligada no gateway.yaml entregue", "O valor no perfil que vem com o gateway"},
	{"Muda sem reiniciar", "Pode ser trocada no console ou na API com feature_management ligada"},
	{"Básica para rodar (one-shot)", "O mínimo para um gateway útil numa máquina: chamar modelos com chave virtual, ver uso e logs, gerenciar provedores e modelos no console (proposta do integrador, para o dono revisar)"},
	{"Edição m7gtw (oficial, em refinamento)", "A edição oficial de cada flag, do código (internal/config/feature_editions.go, adotada pelo dono em 2026-12-01), com o motivo dado na proposta"},
	{"Comparada com os gateways", "Não (flag nova): a flag surgiu depois da última comparação e as colunas dos gateways ainda não a avaliaram"},
	{"OSS / Enterprise / Cloud", "Edição gratuita auto-hospedada / só com licença paga / só no serviço gerenciado pago"},
	{"(vazio)", "O gateway não tem a feature, ou a doc não mostrou"},
	{"Linhas 'Só nos outros'", "Capacidades de um gateway que nenhuma flag do m7gtw cobre"},
	{"Gerado por", "scripts/render-feature-table, a partir do código, das docs e dos dados de comparação"},
}
