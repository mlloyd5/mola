package memory

import "strings"

// A view is one table of what Mola recorded, as mola memory shows it. Its
// names stay the same when the tables under it change.
//
// In query, {runs} and {tickets} are the two databases, {views} is the prefix
// of the other views, and {holdout} is the condition on run_profiles p that
// leaves holdout runs out inside a run.
type view struct {
	name    string
	about   string
	columns string // in the order of query
	time    string // the column describe takes the date range from
	tickets bool   // reads tickets.db
	query   string
}

var views = []view{
	{
		name: "events", tickets: true, time: "at",
		about:   "every change to a ticket. kind: create, edit, label, unlabel, link, unlink, claim, release, close, reopen, defer, note",
		columns: "ticket_id,revision,at,actor,run_id,kind,data,writer",
		query: `SELECT ticket_id,revision,at,actor,CASE WHEN actor LIKE 'mola:%' THEN substr(actor,6) ELSE '' END,kind,data,
 CASE WHEN actor='operator' THEN 'operator' WHEN actor LIKE 'mola:%' THEN 'run' ELSE 'mixed' END
 FROM {tickets}.ticket_events`,
	},
	{
		name: "notes", tickets: true, time: "at",
		about:   "what people and runs wrote on tickets: what was tried, learned and left",
		columns: "ticket_id,revision,at,run_id,text,writer",
		query: `SELECT ticket_id,revision,at,run_id,json_extract(data,'$.note'),writer
 FROM {views}events WHERE json_type(data,'$.note')='text' AND json_extract(data,'$.note')!=''`,
	},
	{
		name: "tickets", tickets: true, time: "updated_at",
		about:   "the backlog. labels and links are JSON arrays; writer says who wrote the title, description and acceptance",
		columns: "ticket_id,title,description,acceptance,type,priority,status,assignee,labels,links,created_by,created_at,updated_at,closed_at,writer",
		query: `SELECT id,title,description,acceptance,type,priority,status,assignee,
 (SELECT json_group_array(label) FROM {tickets}.ticket_labels l WHERE l.ticket_id=t.id),
 (SELECT json_group_array(json_object('kind',kind,'other',other_id)) FROM {tickets}.ticket_links l WHERE l.ticket_id=t.id),
 created_by,created_at,updated_at,coalesce(closed_at,''),
 (SELECT CASE WHEN min(writer)=max(writer) THEN min(writer) ELSE 'mixed' END
  FROM {views}events e WHERE e.ticket_id=t.id AND e.kind IN ('create','edit'))
 FROM {tickets}.tickets t`,
	},
	{
		name: "runs", time: "started_at",
		about:   "one row per run of a flow. event is the JSON that started it; ticket_id is the ticket it was started for or claimed. status: running, succeeded, failed, limit, plateau",
		columns: "run_id,flow,ticket_id,status,error,event,cost_usd,steps,description,task_class,started_at,finished_at,holdout,writer",
		query: `SELECT r.id,r.flow,coalesce(CASE WHEN json_valid(r.event) THEN json_extract(r.event,'$.issue') END,
  (SELECT e.ticket_id FROM {views}events e WHERE e.kind='claim' AND e.actor='mola:'||r.id LIMIT 1),''),
 r.status,r.error,r.event,r.cost_usd,r.steps,coalesce(p.description,''),coalesce(p.task_class,''),
 r.started_at,coalesce(r.finished_at,''),coalesce(p.holdout,0),'mixed'
 FROM {runs}.runs r LEFT JOIN {runs}.run_profiles p ON p.run_id=r.id WHERE {holdout}`,
	},
	{
		name: "steps", time: "started_at",
		about:   "one row per step a run finished, in seq order. output is what later steps saw. kind: prompt, parallel, shell, gate, score, accept. next is the step after it, '' for the last",
		columns: "run_id,seq,flow,step,kind,status,next,output,judgment,score,error,cost_usd,started_at,finished_at,holdout,writer",
		query: `SELECT s.run_id,s.seq,r.flow,s.step,s.kind,s.status,s.next,s.output,coalesce(j.output,''),s.score,s.error,s.cost_usd,
 s.started_at,s.finished_at,coalesce(p.holdout,0),'run'
 FROM {runs}.steps s JOIN {runs}.runs r ON r.id=s.run_id
 LEFT JOIN {runs}.judgments j ON j.run_id=s.run_id AND j.seq=s.seq
 LEFT JOIN {runs}.run_profiles p ON p.run_id=s.run_id WHERE {holdout}`,
	},
	{
		name: "calls", time: "started_at",
		about:   "one row per prompt an agent answered. branch is -1 for an ordinary prompt, -2 for a judge, else the branch of a parallel step; winner is 1 for the branch that was kept. outcome is ok or why it failed, detail its message",
		columns: "run_id,seq,branch,flow,step,agent,harness,model,outcome,detail,output,score,winner,turns,denials,session_id,cost_usd,cost_known,cost_estimated,input_tokens,output_tokens,cache_read_tokens,prompt_sha256,started_at,finished_at,holdout,writer",
		query: `SELECT i.run_id,i.seq,i.branch_index,r.flow,i.step,i.agent,i.harness,i.model,i.outcome,i.detail,
 coalesce(CASE i.branch_index WHEN -1 THEN s.output WHEN -2 THEN j.output ELSE c.output END,''),
 coalesce(c.score,CASE i.branch_index WHEN -1 THEN s.score END),c.winner,
 i.turns,i.denials,i.session_id,i.cost_usd,i.cost_known,i.cost_estimated,i.input_tokens,i.output_tokens,i.cache_read,i.prompt_sha256,
 i.started_at,i.finished_at,coalesce(p.holdout,0),'run'
 FROM {runs}.invocations i JOIN {runs}.runs r ON r.id=i.run_id
 LEFT JOIN {runs}.steps s ON s.run_id=i.run_id AND s.seq=i.seq
 LEFT JOIN {runs}.judgments j ON j.run_id=i.run_id AND j.seq=i.seq
 LEFT JOIN {runs}.candidates c ON c.run_id=i.run_id AND c.seq=i.seq AND c.branch_index=i.branch_index
 LEFT JOIN {runs}.run_profiles p ON p.run_id=i.run_id WHERE {holdout}`,
	},
	{
		name: "findings", time: "at",
		about:   "one row per problem a reviewer reported. severity: critical, high, medium, low. status: candidate (nobody has checked it), reproduced, confirmed, refuted, dismissed, invalid (no such file or lines). group_id is shared by findings of one step about overlapping lines. command and exit are the last try to reproduce it; exit 1 showed the problem. head is the commit it is about, dirty 1 if there were other changes",
		columns: "finding_id,run_id,seq,branch,flow,step,agent,severity,status,title,file,line_start,line_end,body,recommendation,group_id,reason,command,exit,head,dirty,at,decided_at,holdout,writer",
		query: `SELECT f.id,f.run_id,f.seq,f.branch,r.flow,v.step,v.agent,f.severity,f.status,f.title,f.file,f.line_start,f.line_end,
 f.body,f.recommendation,f.group_id,f.reason,coalesce(x.command,''),x.exit,v.head,v.dirty,v.at,f.decided_at,coalesce(p.holdout,0),
 CASE f.decided_at WHEN '' THEN 'run' ELSE 'mixed' END
 FROM {runs}.findings f JOIN {runs}.review_reports v ON v.run_id=f.run_id AND v.seq=f.seq AND v.branch=f.branch
 JOIN {runs}.runs r ON r.id=f.run_id
 LEFT JOIN {runs}.finding_runs x ON x.id=(SELECT max(id) FROM {runs}.finding_runs WHERE finding_id=f.id)
 LEFT JOIN {runs}.run_profiles p ON p.run_id=f.run_id WHERE {holdout}`,
	},
	{
		name: "messages", time: "at",
		about:   "what agents told each other on the message board. kind: note, question, result, objection. piece is what a result finished or an objection reopened. ticket_id is the ticket it is about, or ''. reply_to is a message_id or 0; branch is -1 outside a parallel step; run_id is '' for the operator",
		columns: "message_id,topic,kind,piece,ticket_id,reply_to,body,run_id,seq,branch,flow,step,agent,at,holdout,writer",
		query: `SELECT m.id,m.topic,m.kind,m.piece,m.ticket,m.reply_to,m.body,m.run_id,m.seq,m.branch,coalesce(r.flow,''),m.step,m.agent,m.at,coalesce(p.holdout,0),
 CASE m.run_id WHEN '' THEN 'operator' ELSE 'run' END
 FROM {runs}.messages m LEFT JOIN {runs}.runs r ON r.id=m.run_id
 LEFT JOIN {runs}.run_profiles p ON p.run_id=m.run_id WHERE {holdout}`,
	},
	{
		name: "prompts", time: "at",
		about:   "each different prompt once, with the first call that used it and how many did. Join calls on prompt_sha256 for the rest",
		columns: "prompt_sha256,text,run_id,seq,step,at,calls,writer",
		query: `SELECT q.hash,q.text,i.run_id,i.seq,i.step,i.started_at,
 (SELECT count(*) FROM {runs}.invocations x LEFT JOIN {runs}.run_profiles p ON p.run_id=x.run_id WHERE x.prompt_sha256=q.hash AND {holdout}),'mixed'
 FROM {runs}.prompts q JOIN {runs}.invocations i ON i.rowid=(
  SELECT x.rowid FROM {runs}.invocations x LEFT JOIN {runs}.run_profiles p ON p.run_id=x.run_id
  WHERE x.prompt_sha256=q.hash AND {holdout} ORDER BY x.started_at,x.run_id,x.seq,x.branch_index LIMIT 1)`,
	},
}

// The full-text indexes. MATCH needs the tables themselves, and they hold
// nothing the views leave out.
var indexes = []struct{ name, columns, about, empty string }{
	{
		name: "run_search", columns: "kind,run_id,seq,branch,step,at,body",
		about: "the words of outputs, errors, prompts and findings (kind)",
		empty: "CREATE VIRTUAL TABLE temp.run_search USING fts5(kind,run_id,seq,branch,step,at,body)",
	},
	{
		name: "ticket_search", columns: "ticket_id,field,body",
		about: "the words of tickets. field: title, description, acceptance, note",
		empty: "CREATE VIRTUAL TABLE temp.ticket_search USING fts5(ticket_id,field,body)",
	},
}

// create is the SQL for v. The view a query names reads another one, which
// has a name it can't know: see guard. With no database there are no rows.
func (v view) create(prefix string, names *strings.Replacer, missing bool) string {
	body := names.Replace(v.query)
	if missing {
		body = "SELECT " + strings.TrimSuffix(strings.Repeat("NULL,", strings.Count(v.columns, ",")+1), ",") + " WHERE 0"
	}
	return "CREATE TEMP VIEW " + prefix + v.name + "(" + v.columns + ") AS " + body + ";\n" +
		"CREATE TEMP VIEW " + v.name + " AS SELECT * FROM " + prefix + v.name + ";\n"
}
