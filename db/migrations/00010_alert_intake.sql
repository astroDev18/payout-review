-- Step 6, wired: the system user alert intake (webhooks and Slack) records its audit entries as,
-- and the one allowed change to what a case is about: linking an early alert to its customer.
-- +goose Up
INSERT INTO users (id, role) VALUES ('alert-intake', 'system');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_case_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    target       case_statuses%ROWTYPE;
    first_status varchar(32);
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'case % cannot be deleted', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    SELECT * INTO target FROM case_statuses WHERE case_type = NEW.case_type AND status = NEW.status;
    IF (NEW.assignee_id IS NOT NULL) <> target.needs_assignee THEN
        RAISE EXCEPTION 'a % case that is % % an assignee', NEW.case_type, NEW.status,
            CASE WHEN target.needs_assignee THEN 'needs' ELSE 'cannot have' END
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'INSERT' THEN
        SELECT initial_status INTO first_status FROM case_types WHERE case_type = NEW.case_type;
        IF NEW.status <> first_status THEN
            RAISE EXCEPTION 'a new % case must start %', NEW.case_type, first_status
                USING ERRCODE = 'restrict_violation';
        END IF;
        RETURN NEW;
    END IF;
    -- The one change to what a case is about: an alert case raised before its customer was on
    -- file is linked to them once they arrive, by the customer ID the alert named. Nothing else
    -- moves in that update.
    IF OLD.customer_id IS NULL AND NEW.customer_id IS NOT NULL AND NEW.case_type = 'alert'
       AND ROW(NEW.id, NEW.case_type, NEW.created_by, NEW.opened_at, NEW.status, NEW.assignee_id, NEW.opening)
           IS NOT DISTINCT FROM ROW(OLD.id, OLD.case_type, OLD.created_by, OLD.opened_at, OLD.status, OLD.assignee_id, OLD.opening)
       AND EXISTS (SELECT 1 FROM alert_cases a WHERE a.id = NEW.id AND a.customer_ref = NEW.customer_id) THEN
        RETURN NEW;
    END IF;
    IF ROW(NEW.id, NEW.case_type, NEW.customer_id, NEW.created_by, NEW.opened_at)
       IS DISTINCT FROM ROW(OLD.id, OLD.case_type, OLD.customer_id, OLD.created_by, OLD.opened_at) THEN
        RAISE EXCEPTION 'what case % is about cannot change', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM case_transitions WHERE case_type = OLD.case_type AND from_status = OLD.status) THEN
        RAISE EXCEPTION '% case % is % and final', OLD.case_type, OLD.id, OLD.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    -- Staying put is only a reassignment, and only where the status allows one.
    IF NEW.status = OLD.status AND target.reassignable AND NEW.assignee_id IS DISTINCT FROM OLD.assignee_id THEN
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM case_transitions t
        WHERE t.case_type = NEW.case_type AND t.from_status = OLD.status AND t.to_status = NEW.status
          AND (NOT t.same_assignee OR NEW.assignee_id IS NOT DISTINCT FROM OLD.assignee_id)
    ) THEN
        RAISE EXCEPTION 'a % case cannot move from % to %', NEW.case_type, OLD.status, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'audit entries name this user; this migration is never reversed';
END $$;
-- +goose StatementEnd
