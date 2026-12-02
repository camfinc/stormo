Run an API-format ComfyUI `workflow` (node id → `{class_type, inputs}`) on Comfy Cloud. Hand over the
files it needs (`files: ["/shared/<layer>/…/ref.png"]`) and say where each goes in `uploads`
(`{"1": {"image": "ref.png"}}`: node 1's `image` input gets the uploaded file's Comfy name). The job
waits for the run and writes every output file to your `out` folder as `<name>.<ext>` (then
`<name>-2…`); outputs that are not files (a node's text, a task id shown with a preview node) come
back as they are in `outputs`.

- `dry_run: true` uploads the inputs and validates the graph (nodes, links, inputs) without running
  it: check a graph you built before a paid run.
- A run is paid on the instance's account the moment it starts. If the job ends before the run
  (it says so, with the `prompt_id`), start `op: fetch` with that `prompt_id` later: never submit the
  same graph again, it bills twice. `op: status` tells you where a run is.
- Partner nodes (GPT Image, Seedance, Veo, Kling, ElevenLabs…) need their dynamic inputs sent with
  their full dotted names (`model.prompt`, `model.reference_images.image_1`), as Comfy's node
  catalog lists them.

Answer: `{prompt_id, status, files, outputs, uploads, spend_prompt}`; `spend_prompt` is Comfy's
own quote for the run, when it gave one.
