//! Tauri 2 application shell: wiring Rust Core, команды и события для UI.
//!
//! UI не обращается к системным API напрямую — только через команды и события,
//! предоставляемые здесь (§11.3 ТЗ).

mod commands;
mod notifications;
mod settings;
mod state;
mod tray;
mod windowstore;

use commands::windows::WindowPayloads;
use state::AppState;
use tauri::{Manager, WindowEvent};

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_notification::init())
        .manage(AppState::new())
        .manage(WindowPayloads::default())
        .manage(windowstore::WindowStore::default())
        // Крестик закрывает окно в трей, а не приложение: процесс продолжает
        // работать (события, уведомления, локальные операции). Полный выход —
        // пункт «Выход» в меню трея или ⌘Q.
        .on_window_event(|window, event| {
            if let WindowEvent::CloseRequested { api, .. } = event {
                if window.label() == "main" {
                    let _ = window.hide();
                    api.prevent_close();
                }
            }
            // Геометрия каждого окна фиксируется при перемещении и изменении
            // размера — с дебаунсом записи (§10.3–§10.5 ТЗ multi-window).
            if matches!(event, WindowEvent::Moved(_) | WindowEvent::Resized(_)) {
                let app = window.app_handle();
                commands::windows::record_window_geometry(&app, window);
                windowstore::schedule_persist(&app);
            }
            // Закрытое окно уходит из конфигурации: после перезапуска оно не
            // возвращается (§10.8), а остальная конфигурация сохраняется сразу.
            if let WindowEvent::Destroyed = event {
                if window.label() != "main" {
                    let app = window.app_handle();
                    app.state::<windowstore::WindowStore>().forget(window.label());
                    windowstore::persist(&app);
                }
            }
        })
        .invoke_handler(tauri::generate_handler![
            // connection (S1)
            commands::connection::get_connection_status,
            commands::connection::sync_now,
            commands::connection::get_server_profile,
            commands::connection::connect_server,
            commands::connection::disconnect_server,
            commands::connection::send_protocol_message,
            // server api / auth (S1, §16)
            commands::server::ping_server,
            commands::server::login_server,
            commands::server::set_server_token,
            commands::server::get_server_auth,
            commands::server::sync_state,
            // settings (S1)
            commands::settings::get_settings,
            commands::settings::set_ui_locale,
            commands::settings::update_settings,
            // tray (оболочка): счётчики рейки для меню системного трея
            tray::tray_set_counts,
            // tasks (S2)
            commands::tasks::list_tasks,
            commands::tasks::create_task,
            commands::tasks::delete_task,
            commands::tasks::update_task,
            commands::tasks::delegate_task,
            commands::tasks::analyze_commitments,
            commands::tasks::list_projects,
            commands::tasks::list_agents,
            commands::tasks::list_workspaces,
            commands::tasks::list_goals,
            commands::tasks::create_goal,
            commands::tasks::set_task_recurrence,
            commands::tasks::clear_task_recurrence,
            commands::tasks::undelegate_task,
            commands::tasks::list_users,
            commands::tasks::list_artifacts,
            // repositories (§20: общие репозитории проекта + локальные копии)
            commands::repos::list_project_repositories,
            commands::repos::create_project_repository,
            commands::repos::update_project_repository,
            commands::repos::delete_project_repository,
            commands::repos::list_checkouts,
            commands::repos::set_checkout,
            commands::repos::remove_checkout,
            commands::repos::probe_folder,
            commands::repos::complete_folder,
            commands::repos::get_home_dir,
            commands::repos::list_sagas,
            commands::gitinspect::inspect_checkout,
            commands::gitinspect::list_repo_worktrees,
            commands::gitinspect::checkout_diff,
            commands::gitinspect::check_apply_patch,
            commands::gitinspect::apply_patch,
            // work sessions (§12 этап 1: долговременный рабочий контекст)
            commands::worksessions::list_work_sessions,
            commands::worksessions::create_work_session,
            commands::worksessions::get_work_session,
            commands::worksessions::update_work_session,
            commands::worksessions::archive_work_session,
            commands::worksessions::delete_work_session,
            commands::worksessions::add_work_session_link,
            commands::worksessions::remove_work_session_link,
            commands::worksessions::session_git_activity,
            commands::worksessions::summarize_work_session,
            commands::worksessions::list_work_session_members,
            commands::worksessions::add_work_session_member,
            commands::worksessions::remove_work_session_member,
            commands::worksessions::session_member_changes,
            commands::environments::inspect_environment,
            commands::environments::open_terminal,
            commands::environments::open_in_ide,
            commands::environments::env_run_command,
            commands::environments::env_compose_action,
            commands::terminal::terminal_open,
            commands::terminal::terminal_write,
            commands::terminal::terminal_resize,
            commands::terminal::terminal_close,
            commands::terminal::terminal_list,
            commands::terminal::terminal_close_session,
            // inbox (S2)
            commands::inbox::list_inbox,
            commands::inbox::create_inbox_item,
            commands::inbox::triage_inbox_item,
            // calendar (S3)
            commands::calendar::list_calendar_events,
            commands::calendar::list_calendar_conflicts,
            commands::calendar::list_planning_suggestions,
            commands::calendar::list_time_blocks,
            commands::calendar::create_time_block,
            commands::calendar::move_time_block,
            commands::calendar::delete_time_block,
            commands::calendar::resolve_planning_suggestion,
            // agents (S4)
            commands::agents::list_agent_tasks,
            commands::agents::list_dialog,
            commands::agents::send_message,
            commands::agents::edit_message,
            commands::agents::delete_dialog,
            commands::agents::cancel_agent_task,
            // операции жизненного цикла Run (§5.2 контракта паритета):
            // сообщение / инструкция Run / новый Run / продолжение /
            // прерывание хода / остановка Run — разные семантики (C-04)
            commands::agents::add_run_instruction,
            commands::agents::continue_run,
            commands::agents::start_run,
            commands::agents::stop_run,
            commands::agents::cancel_turn,
            commands::agents::list_artifact_annotations,
            commands::agents::add_artifact_annotation,
            commands::agents::delete_artifact_annotation,
            commands::agents::list_agent_activity,
            commands::agents::list_agent_runs,
            commands::agents::get_agent_run,
            commands::agents::get_agent_run_activity,
            commands::agents::review_artifact,
            commands::agents::get_artifact,
            commands::agents::update_artifact,
            commands::agents::upload_chat_attachment,
            commands::agents::save_artifact_file,
            // хранилище песочниц проекта (§7 sandbox-storage): браузер файлов
            commands::storage::storage_overview,
            commands::storage::storage_list_dir,
            commands::storage::storage_search,
            commands::storage::storage_read_file,
            commands::storage::trace_image,
            commands::storage::storage_save_file,
            commands::storage::storage_download_archive,
            commands::storage::storage_delete_file,
            commands::storage::storage_upload_file,
            // отдельные окна: согласование артефакта, трасса рана, сессия,
            // наблюдение, браузер хранилища
            commands::windows::open_entity_window,
            commands::windows::open_artifact_review,
            commands::windows::open_storage_window,
            commands::windows::close_window,
            commands::windows::get_window_payload,
            // hitl (S4)
            commands::hitl::list_hitl_requests,
            commands::hitl::decide_hitl,
            commands::hitl::defer_hitl,
            commands::hitl::respond_to_hitl,
            // execution (S5)
            commands::execution::list_execution_nodes,
            commands::execution::list_execution_sessions,
            commands::execution::execute_tool_request,
            commands::execution::cancel_tool_request,
            // среды исполнения (§3, §13): реестр, доступность, мандаты
            commands::targets::list_execution_targets,
            commands::targets::get_execution_target,
            commands::targets::create_execution_target,
            commands::targets::update_execution_target,
            commands::targets::revoke_execution_target,
            commands::targets::delete_execution_target,
            commands::targets::reinstate_workstation,
            commands::targets::probe_ssh_host_key,
            commands::targets::create_execution_workspace,
            commands::targets::delete_execution_workspace,
            commands::targets::list_execution_mandates,
            commands::targets::revoke_execution_mandate,
            // учётные данные Credential Broker (§9): метаданные и запись значений
            commands::secrets::list_secrets,
            commands::secrets::create_secret,
            commands::secrets::set_secret_value,
            commands::secrets::delete_secret,
            // execution control plane (§5–§13): Control Room, управление, вмешательства,
            // аналитика, Alerts и Watch
            commands::ecp::ecp_control_room,
            commands::ecp::ecp_run_action,
            commands::ecp::ecp_stop_operation,
            commands::ecp::ecp_emergency_stop_target,
            commands::ecp::ecp_pause_target,
            commands::ecp::ecp_list_sessions,
            commands::ecp::ecp_mandate_action,
            commands::ecp::ecp_create_intervention,
            commands::ecp::ecp_list_interventions,
            commands::ecp::ecp_get_intervention,
            commands::ecp::ecp_acknowledge_intervention,
            commands::ecp::ecp_cancel_intervention,
            commands::ecp::ecp_execution_events,
            commands::ecp::ecp_run_operations,
            commands::ecp::ecp_run_intent_map,
            commands::ecp::ecp_run_deviations,
            commands::ecp::ecp_list_alerts,
            commands::ecp::ecp_get_alert,
            commands::ecp::ecp_acknowledge_alert,
            commands::ecp::ecp_resolve_alert,
            commands::ecp::ecp_react_alert,
            commands::ecp::ecp_list_watches,
            commands::ecp::ecp_create_watch,
            commands::ecp::ecp_update_watch,
            commands::ecp::ecp_delete_watch,
            commands::ecp::ecp_console_tail,
            commands::ecp::ecp_console_stream_start,
            commands::ecp::ecp_console_stream_stop,
            // notifications (S6)
            commands::notifications::list_notifications,
            commands::notifications::get_notification_settings,
            commands::notifications::mark_notification_read,
            commands::notifications::update_notification_settings,
            // cockpit (S6/S7)
            commands::cockpit::list_widgets,
            commands::cockpit::save_widget,
            commands::cockpit::remove_widget,
            commands::cockpit::list_widget_suggestions,
            // team os (§4–§13)
            commands::teamos::team_list_workspaces,
            commands::teamos::team_create_workspace,
            commands::teamos::team_update_workspace,
            commands::teamos::team_workspace_members,
            commands::teamos::team_add_workspace_member,
            commands::teamos::team_remove_workspace_member,
            commands::teamos::team_list_stages,
            commands::teamos::team_create_stage,
            commands::teamos::team_reorder_stages,
            commands::teamos::team_update_stage,
            commands::teamos::team_transition_stage,
            commands::teamos::team_archive_stage,
            commands::teamos::team_list_goals,
            commands::teamos::team_update_goal,
            commands::teamos::team_archive_goal,
            commands::teamos::team_set_goal_status,
            commands::teamos::team_list_discussions,
            commands::teamos::team_create_discussion,
            commands::teamos::team_discussion_messages,
            commands::teamos::team_post_discussion_message,
            commands::teamos::team_close_discussion,
            commands::teamos::team_reopen_discussion,
            commands::teamos::team_activity,
            commands::teamos::team_list_budgets,
            commands::teamos::team_create_budget,
            commands::teamos::team_update_budget,
            commands::teamos::team_archive_budget,
            commands::teamos::team_cost_summary,
        ])
        .setup(|app| {
            tray::init(app)?;
            // Окна прошлого запуска возвращаются в той же конфигурации:
            // геометрия клампится в доступные мониторы (§9–§10 ТЗ multi-window).
            commands::windows::restore_windows(app.handle());
            // Узел сам подхватывает запросы локального исполнения (§5.2):
            // агенту не нужен ручной переход в Execution Panel.
            commands::execution::spawn_auto_executor(app.handle().clone());
            notifications::init(app)?;
            // Авто-вход: настройки + токен из Secure Storage, канал событий.
            tauri::async_runtime::spawn(commands::server::bootstrap_autologin(app.handle().clone()));
            Ok(())
        })
        .run(tauri::generate_context!())
        .expect("error while running Temporality Desktop");
}
