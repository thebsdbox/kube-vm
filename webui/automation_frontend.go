package webui

const automationHTML = `
		<details class="panel" id="automation-panel">
			<summary><div><strong>Automation</strong><small>Reusable, ordered VM provisioning over SSH</small></div></summary>
			<div class="content">
				<p class="section-note">Each group creates its VMs from a template, waits for SSH, then executes commands in order. All nodes in a group finish before the next group starts. Templates need a base disk with an SSH server and the selected guest user. Template MACs and TAP names become unique per-node identities unless explicitly overridden. Configure networking so cluster nodes can reach each other; new TAPs are not automatically attached to host bridges.</p>
				<div class="config-tools">
					<div class="field"><label for="automation-library">Saved automations</label><select id="automation-library"><option value="">New automation</option></select></div>
					<div class="actions"><button type="button" class="ghost" id="automation-new">New</button><button type="button" class="ghost" id="automation-delete">Delete</button><button type="button" class="ghost" id="automation-refresh">Refresh</button></div>
				</div>
				<label for="automation-name">Automation name</label><input id="automation-name" placeholder="Production cluster" maxlength="200" />
				<h3>Provisioning map</h3>
				<p class="section-note">Each tile is a VM. Select a VM to edit its group, or select a command to jump to its script.</p>
				<div id="automation-map" class="automation-map" aria-live="polite"></div>
				<div id="automation-steps" class="nic-rows"></div>
				<div class="actions"><button type="button" class="ghost" id="automation-add">Add node group</button><button type="button" class="ghost" id="automation-example">Load K3s cluster example</button></div>
				<div class="actions"><button type="button" class="primary" id="automation-save">Save automation</button><button type="button" class="primary" id="automation-run">Save and run</button><button type="button" class="ghost" id="automation-export">Export JSON</button><label>Import JSON<input type="file" id="automation-import" accept=".json,application/json" /></label></div>
				<p class="section-note">Use <code>{{vm.uid}}</code>, <code>{{vm.index}}</code> (1-based), <code>{{vm.mac}}</code> or <code>{{vm.ip}}</code> in commands. Capture stdout as a named output, then reference <code>{{group.output}}</code> in later commands or groups. Overrides support variables available before boot, but not <code>{{vm.ip}}</code>. Group outputs refer to the last completed node. Substitution is literal shell text, not automatic quoting.</p>
				<p class="section-note">Automations and run logs are stored on the daemon, not in this browser. Commands and captured outputs may contain secrets. Only trusted operators should have the web token. Cancellation closes SSH but does not roll back remote commands or stop created VMs. Each new run creates new VMs.</p>
				<div class="status" role="status" aria-live="polite" id="automation-status"></div>
				<h3>Run history</h3><div id="automation-runs"></div>
			</div>
		</details>
`

const automationScript = `
		let automationID = '';
		let automationDefinitions = [];
		let automationTemplates = [];
		let automationGroups = [];
		let automationBusy = false;
		const automationStatus = document.getElementById('automation-status');
		const automationSteps = document.getElementById('automation-steps');
		const automationMap = document.getElementById('automation-map');
		function automationError(err) { automationStatus.textContent = String(err.message || err); }
		function focusAutomationTarget(id) {
			const target = document.getElementById(id);
			if (!target) return;
			target.scrollIntoView({behavior:'smooth', block:'center'});
			target.focus({preventScroll:true});
		}
		function automationField(parent, title, value, type) {
			const label = document.createElement('label');
			label.textContent = title;
			const input = document.createElement(type === 'textarea' ? 'textarea' : 'input');
			if (type !== 'textarea') input.type = type || 'text';
			if (type === 'checkbox') input.checked = !!value;
			else input.value = value == null ? '' : String(value);
			label.appendChild(input); parent.appendChild(label);
			return input;
		}
		function automationButton(parent, text, action) {
			const button = document.createElement('button');
			button.type = 'button'; button.className = 'ghost'; button.textContent = text;
			button.addEventListener('click', () => { try { action(); } catch (err) { automationError(err); } });
			parent.appendChild(button); return button;
		}
		function automationDefaultGroup() {
			return {name: 'group' + (automationGroups.length + 1), template: automationTemplates[0]?.id || '', count: 1, user: 'root', accept_new_host_key: false, commands: [{script: 'hostname', capture: ''}]};
		}
		function renderAutomationGroups() {
			automationSteps.replaceChildren();
			automationMap.replaceChildren();
			if (!automationGroups.length) {
				automationMap.textContent = 'Add a node group to preview its VMs and commands.';
				return;
			}
			automationGroups.forEach((step, index) => {
				const card = document.createElement('fieldset');
				card.className = 'nic-row';
				card.id = 'automation-group-' + index;
				card.tabIndex = -1;
				const legend = document.createElement('legend'); legend.textContent = 'Group ' + (index + 1); card.appendChild(legend);
				const grid = document.createElement('div'); grid.className = 'grid'; card.appendChild(grid);
				const bind = (title, key, type, fallback) => {
					const input = automationField(grid, title, step[key] ?? fallback, type);
					if (type === 'number') { input.min = '1'; input.step = '1'; }
					input.addEventListener('input', () => { step[key] = type === 'checkbox' ? input.checked : type === 'number' ? Number(input.value) : input.value; });
					return input;
				};
				bind('Group name (variable prefix)', 'name', 'text', '');
				const templateLabel = document.createElement('label'); templateLabel.textContent = 'VM template';
				const select = document.createElement('select');
				const empty = document.createElement('option'); empty.value = ''; empty.textContent = 'Select template'; select.appendChild(empty);
				for (const template of automationTemplates) {
					const option = document.createElement('option'); option.value = template.id; option.textContent = template.name; select.appendChild(option);
				}
				if (step.template && !automationTemplates.some(t => t.id === step.template)) {
					const missing = document.createElement('option'); missing.value = step.template; missing.textContent = step.template + ' (unavailable)'; select.appendChild(missing);
				}
				select.value = step.template || '';
				select.addEventListener('change', () => step.template = select.value);
				templateLabel.appendChild(select); grid.appendChild(templateLabel);
				const count = bind('Number of VMs', 'count', 'number', 1); count.max = '64';
				bind('SSH guest username', 'user', 'text', 'root');
				bind('Guest IP override (optional, for TAP)', 'host', 'text', '');
				const port = bind('SSH port', 'port', 'number', 22); port.max = '65535';
				const ready = bind('SSH readiness timeout (seconds)', 'ready_timeout_sec', 'number', 300); ready.max = '3600';
				const timeout = bind('Command timeout (seconds)', 'command_timeout_sec', 'number', 600); timeout.max = '86400';
				bind('SSH host-key fingerprint (SHA256:...)', 'host_key', 'text', '');
				bind('Trust first SSH host key for this new VM (TOFU)', 'accept_new_host_key', 'checkbox', false);
				const overrides = automationField(card, 'Template overrides (JSON object; e.g. {"mem":2048,"cpu":2,"mac":"{{vm.mac}}"})', JSON.stringify(step.overrides || {}, null, 2), 'textarea');
				overrides.rows = 3;
				overrides.addEventListener('input', () => {
					try {
						const value = JSON.parse(overrides.value);
						if (!value || Array.isArray(value) || typeof value !== 'object') throw new Error('Overrides must be a JSON object');
						step.overrides = value; overrides.setCustomValidity('');
					} catch (err) { overrides.setCustomValidity(err.message); }
				});
				step.commands.forEach((command, commandIndex) => {
					const commandBox = document.createElement('div'); commandBox.className = 'nic-row'; card.appendChild(commandBox);
					commandBox.id = 'automation-command-' + index + '-' + commandIndex;
					const script = automationField(commandBox, 'Command ' + (commandIndex + 1) + ' (remote shell; nonzero exit stops the run)', command.script, 'textarea');
					script.id = 'automation-script-' + index + '-' + commandIndex;
					script.rows = 4; script.addEventListener('input', () => command.script = script.value);
					const capture = automationField(commandBox, 'Capture stdout as (optional)', command.capture || '');
					capture.addEventListener('input', () => command.capture = capture.value);
					const actions = document.createElement('div'); actions.className = 'actions'; commandBox.appendChild(actions);
					automationButton(actions, 'Move command up', () => {
						if (commandIndex > 0) { [step.commands[commandIndex - 1], step.commands[commandIndex]] = [step.commands[commandIndex], step.commands[commandIndex - 1]]; renderAutomationGroups(); }
					});
					automationButton(actions, 'Remove command', () => { step.commands.splice(commandIndex, 1); renderAutomationGroups(); });
				});
				const actions = document.createElement('div'); actions.className = 'actions'; card.appendChild(actions);
				automationButton(actions, 'Add command', () => { step.commands.push({script: '', capture: ''}); renderAutomationGroups(); });
				automationButton(actions, 'Move group up', () => {
					if (index > 0) { [automationGroups[index - 1], automationGroups[index]] = [automationGroups[index], automationGroups[index - 1]]; renderAutomationGroups(); }
				});
				automationButton(actions, 'Move group down', () => {
					if (index + 1 < automationGroups.length) { [automationGroups[index + 1], automationGroups[index]] = [automationGroups[index], automationGroups[index + 1]]; renderAutomationGroups(); }
				});
				automationButton(actions, 'Remove group', () => { automationGroups.splice(index, 1); renderAutomationGroups(); });
				automationSteps.appendChild(card);

				const mapGroup = document.createElement('section'); mapGroup.className = 'automation-map-group';
				const heading = document.createElement('h4'); heading.textContent = (index + 1) + '. ' + (step.name || 'Unnamed group'); mapGroup.appendChild(heading);
				const nodes = document.createElement('div'); nodes.className = 'automation-map-nodes';
				const vmCount = Math.max(0, Math.min(64, Math.floor(Number(step.count) || 0)));
				const template = automationTemplates.find(item => item.id === step.template);
				for (let vmIndex = 0; vmIndex < vmCount; vmIndex++) {
					const vm = document.createElement('article'); vm.className = 'automation-map-vm';
					const vmLink = document.createElement('button'); vmLink.type = 'button'; vmLink.className = 'automation-map-vm-link';
					vmLink.textContent = '▣ VM ' + (vmIndex + 1) + (template ? ' · ' + template.name : step.template ? ' · ' + step.template : '');
					vmLink.setAttribute('aria-label', 'Edit VM ' + (vmIndex + 1) + ' in group ' + (step.name || (index + 1)));
					vmLink.addEventListener('click', () => focusAutomationTarget(card.id));
					vm.appendChild(vmLink);
					const commands = document.createElement('div'); commands.className = 'automation-map-commands';
					step.commands.forEach((command, commandIndex) => {
						const commandLink = document.createElement('button'); commandLink.type = 'button'; commandLink.className = 'automation-map-command';
						commandLink.setAttribute('aria-label', 'Edit command ' + (commandIndex + 1) + ' for VM ' + (vmIndex + 1) + ' in group ' + (step.name || (index + 1)));
						const icon = document.createElement('span'); icon.className = 'automation-map-command-icon'; icon.setAttribute('aria-hidden', 'true'); icon.textContent = '</>';
						const text = document.createElement('span'); text.className = 'automation-map-command-text'; text.textContent = (commandIndex + 1) + '. ' + (command.script || 'Empty command');
						commandLink.appendChild(icon); commandLink.appendChild(text);
						commandLink.addEventListener('click', () => focusAutomationTarget(scriptID(index, commandIndex)));
						commands.appendChild(commandLink);
					});
					vm.appendChild(commands); nodes.appendChild(vm);
				}
				if (!vmCount) {
					const empty = document.createElement('p'); empty.className = 'section-note'; empty.textContent = 'Set the VM count to preview nodes.'; nodes.appendChild(empty);
				}
				mapGroup.appendChild(nodes); automationMap.appendChild(mapGroup);
			});
		}
		function scriptID(groupIndex, commandIndex) { return 'automation-script-' + groupIndex + '-' + commandIndex; }
		function loadAutomation(definition) {
			automationID = definition.id || '';
			document.getElementById('automation-name').value = definition.name || '';
			automationGroups = structuredClone(definition.steps || []);
			document.getElementById('automation-library').value = automationID;
			renderAutomationGroups();
		}
		function collectAutomation() {
			for (const input of automationSteps.querySelectorAll('input,textarea,select')) {
				if (!input.reportValidity()) throw new Error('Correct the highlighted automation field.');
			}
			if (!automationGroups.length) throw new Error('Add at least one node group.');
			return {id: automationID, name: document.getElementById('automation-name').value.trim(), steps: structuredClone(automationGroups)};
		}
		async function refreshAutomations(updateTemplates) {
			if (updateTemplates) {
				const catalog = await api('/api/v1/configs/global');
				automationTemplates = (catalog.configs || []).filter(item => item.source === 'template');
				renderAutomationGroups();
			}
			const body = await api('/api/v1/automations');
			automationDefinitions = body.automations || [];
			const library = document.getElementById('automation-library');
			library.replaceChildren();
			const fresh = document.createElement('option'); fresh.value = ''; fresh.textContent = 'New automation'; library.appendChild(fresh);
			for (const d of automationDefinitions) {
				const option = document.createElement('option'); option.value = d.id; option.textContent = d.name; library.appendChild(option);
			}
			library.value = automationID;
			const runs = document.getElementById('automation-runs'); runs.replaceChildren();
			const history = (body.runs || []).slice().reverse();
			if (!history.length) runs.textContent = 'No runs yet.';
			for (const run of history) {
				const details = document.createElement('details'); details.className = 'nic-row';
				const summary = document.createElement('summary');
				summary.textContent = run.definition.name + ' - ' + run.status + ' - ' + new Date(run.started_at).toLocaleString();
				details.appendChild(summary);
				const log = document.createElement('pre'); log.style.whiteSpace = 'pre-wrap';
				log.textContent = run.id + (run.error ? '\n' + run.error : '') + '\n' + (run.nodes || []).map(node => node.uid + ' [' + node.status + ']\n' + (node.outputs || []).join('\n')).join('\n\n');
				details.appendChild(log);
				if (run.status === 'running') {
					details.open = true;
					automationButton(details, 'Cancel run', () => api('/api/v1/automations/runs?id=' + encodeURIComponent(run.id), {method:'DELETE'}).then(() => { automationStatus.textContent = 'Cancellation requested; created VMs are retained.'; return refreshAutomations(false); }).catch(automationError));
				}
				runs.appendChild(details);
			}
		}
		async function saveAutomation(run) {
			if (automationBusy) return;
			automationBusy = true;
			try {
				const body = await api('/api/v1/automations', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(collectAutomation())});
				automationID = body.automation.id;
				automationStatus.textContent = 'Automation saved.';
				if (run) {
					const result = await api('/api/v1/automations/runs', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({id:automationID})});
					automationStatus.textContent = 'Started ' + result.run.id + '.';
				}
				await refreshAutomations(false);
			} catch (err) { automationError(err); }
			finally { automationBusy = false; }
		}
		document.getElementById('automation-library').addEventListener('change', event => {
			const definition = automationDefinitions.find(d => d.id === event.target.value);
			loadAutomation(definition || {steps: []});
		});
		document.getElementById('automation-new').addEventListener('click', () => loadAutomation({steps: []}));
		document.getElementById('automation-add').addEventListener('click', () => { automationGroups.push(automationDefaultGroup()); renderAutomationGroups(); });
		document.getElementById('automation-save').addEventListener('click', () => saveAutomation(false));
		document.getElementById('automation-run').addEventListener('click', () => saveAutomation(true));
		document.getElementById('automation-refresh').addEventListener('click', () => refreshAutomations(true).then(() => automationStatus.textContent = 'Library refreshed.').catch(automationError));
		document.getElementById('automation-delete').addEventListener('click', async () => {
			if (!automationID || !window.confirm('Delete this saved automation? Run history and VMs will be retained.')) return;
			try {
				await api('/api/v1/automations?id=' + encodeURIComponent(automationID), {method:'DELETE'});
				loadAutomation({steps: []}); await refreshAutomations(false); automationStatus.textContent = 'Automation deleted.';
			} catch (err) { automationError(err); }
		});
		document.getElementById('automation-export').addEventListener('click', () => {
			try {
				const definition = collectAutomation(); delete definition.id;
				const url = URL.createObjectURL(new Blob([JSON.stringify(definition, null, 2)], {type:'application/json'}));
				const link = document.createElement('a'); link.href = url; link.download = 'automation.json'; link.click(); URL.revokeObjectURL(url);
			} catch (err) { automationError(err); }
		});
		document.getElementById('automation-import').addEventListener('change', async event => {
			try {
				const file = event.target.files[0]; if (!file) return;
				if (file.size > 1048576) throw new Error('Automation JSON must not exceed 1 MiB.');
				const definition = JSON.parse(await file.text());
				if (!definition || typeof definition.name !== 'string' || !Array.isArray(definition.steps) || definition.steps.length > 64 || definition.steps.some(s => !s || !Array.isArray(s.commands) || s.commands.length > 128 || s.commands.some(c => !c || typeof c.script !== 'string'))) throw new Error('Invalid automation JSON.');
				delete definition.id; loadAutomation(definition); automationStatus.textContent = 'Imported into editor. Save to persist.';
			} catch (err) { automationError(err); }
			finally { event.target.value = ''; }
		});
		document.getElementById('automation-example').addEventListener('click', () => {
			const template = automationTemplates[0]?.id || '';
			const group = (name, count, commands) => ({name, count, template, user:'root', overrides:{mac:'{{vm.mac}}'}, accept_new_host_key:true, commands});
			loadAutomation({name:'K3s cluster', steps:[
				group('control', 1, [
					{script:'installer=$(mktemp) && curl -sfL https://get.k3s.io -o "$installer" && sh "$installer" server --cluster-init --node-name {{vm.uid}}'},
					{script:'until k3s kubectl get --raw=/readyz >/dev/null 2>&1; do sleep 2; done'},
					{script:'cat /var/lib/rancher/k3s/server/node-token', capture:'token'}
				]),
				group('members', 2, [
					{script:"installer=$(mktemp) && curl -sfL https://get.k3s.io -o \"$installer\" && K3S_URL='https://{{control.ip}}:6443' K3S_TOKEN='{{control.token}}' sh \"$installer\" server --node-name {{vm.uid}}"},
					{script:'until k3s kubectl get --raw=/readyz >/dev/null 2>&1; do sleep 2; done'}
				]),
				group('workers', 3, [
					{script:"installer=$(mktemp) && curl -sfL https://get.k3s.io -o \"$installer\" && K3S_URL='https://{{control.ip}}:6443' K3S_TOKEN='{{control.token}}' sh \"$installer\" agent --node-name {{vm.uid}}"},
					{script:'until test -s /var/lib/rancher/k3s/agent/client-kubelet.crt; do sleep 2; done'}
				])
			]});
			automationStatus.textContent = 'Example requires Linux with curl, a supported init system, unique guest hostnames, and inter-node networking. Review templates, host-key trust and commands before running.';
		});
		document.getElementById('automation-panel').addEventListener('toggle', () => {
			if (document.getElementById('automation-panel').open) refreshAutomations(true).catch(automationError);
		});
		setInterval(() => {
			if (document.getElementById('automation-panel').open) refreshAutomations(false).catch(automationError);
		}, 3000);
`
